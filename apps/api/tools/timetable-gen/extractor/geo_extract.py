"""Coordinate-based (LLM-free) table extractor for TUT bus timetable PDFs.

Reads word bounding boxes from the PDF's real text layer (see
docs/timetable-gen-geo-extractor-plan.md for the design). Uses pdfplumber
(MIT) rather than PyMuPDF (AGPL, unsuitable for this public repo).

Output: a JSON object on stdout shaped like Go's ExtractedData (../types.go),
plus a top-level "warnings" array that geo_extractor.go checks to decide
whether to fall back.
"""

import datetime
import json
import os
import re
import sys

import pdfplumber

TIME_RE = re.compile(r"^\d{1,2}:\d{2}$")
HEADER_LABELS = {"キャンパス発", "駅発着", "駅着発", "キャンパス着", "会館発着", "会館着発"}
TILDE = "～"  # fullwidth - do not mix with halfwidth "~" (see plan 1.4)

# 学生会館's header sometimes arrives as one run-on word with no
# inter-word space (e.g. "キャンパス発会館発着キャンパス着"); split it into
# 3 virtual words proportioned by character count.
MERGED_HEADER_TRIPLES = [
    ("キャンパス発", "会館発着", "キャンパス着"),
    ("キャンパス発", "会館着発", "キャンパス着"),
]

_ZEN2HAN_DIGITS = str.maketrans("０１２３４５６７８９", "0123456789")


def _to_halfwidth_digits(s):
    return s.translate(_ZEN2HAN_DIGITS)


RE_FISCAL_YEAR = re.compile(r"(\d{4})年度")
RE_BARE_YEAR = re.compile(r"^(20\d{2})$")
RE_CALENDAR_YEAR = re.compile(r"(\d{4})年(?=\d{1,2}月)")
# "（１２月２６日～１月３日は運休）" states when buses do NOT run.
RE_SUSPENSION_NOTE = re.compile(r"[（(][^（()）]*運休[^（()）]*[）)]")
RE_NUMERIC_INTERVAL = re.compile(r"\d+分間隔")
# Month is optional per match because a range/list like "８月３日～７日・
# ２４日～２８日運行" only states the month once - later day numbers ("７日",
# "２４日", "２８日") must inherit the most recently seen month.
RE_DATE_PART = re.compile(r"(?:(\d{1,2})月)?(\d{1,2})日")
RE_STATION = re.compile(r"【(.+?)】")
RE_RANGE_MARK = re.compile(r"[～〜~]")
RE_SEGMENT_SPLIT = re.compile(r"[・、]")
SHUTTLE_LABEL = "シャトル運行"
# "・シャトル運行：乗車状況により運行します。" is the legend, not a timetable note.
RE_SHUTTLE_LEGEND = re.compile(SHUTTLE_LABEL + r"[：:]")
# "8/3は状況により" limits the note to some of the table's dates.
RE_NOTE_DATE = re.compile(r"\d+[/月]\d+")


def _parse_date_segments(text):
    """Splits a date declaration into disjoint periods, as [(from_md, to_md)].

    "8月3日～7日・24日～28日運行" is two separate periods, not one 26-day range
    (the old single from/to collapse put phantom buses on 8/8-8/23). A bare
    "N日" inherits the most recently stated month, across separators too.
    """
    segments = []
    current_month = None
    chunk = 0
    pos = 0
    for m in RE_DATE_PART.finditer(text):
        chunk += len(RE_SEGMENT_SPLIT.findall(text[pos:m.start()]))
        pos = m.end()
        month_str, day_str = m.groups()
        if month_str:
            current_month = int(month_str)
        if current_month is None:
            continue
        md = (current_month, int(day_str))
        if segments and segments[-1][0] == chunk:
            segments[-1][1][1] = md
        else:
            segments.append((chunk, [md, md]))
    return [(s[1][0], s[1][1]) for s in segments]


def _classify_daytype(text):
    if "土曜" in text:
        return "saturday"
    if "月" in text and "金" in text and "曜日" in text:
        return "weekday"
    if "休日" in text:
        return "holiday"
    return None


def _find_header_words(words):
    headers = [w for w in words if w["text"] in HEADER_LABELS]
    for w in words:
        for triple in MERGED_HEADER_TRIPLES:
            merged = "".join(triple)
            if w["text"] != merged:
                continue
            total_chars = len(merged)
            cx = w["x0"]
            width = w["x1"] - w["x0"]
            for part in triple:
                pw = width * len(part) / total_chars
                headers.append({
                    "text": part,
                    "x0": cx,
                    "x1": cx + pw,
                    "top": w["top"],
                    "bottom": w["bottom"],
                })
                cx += pw
            break
    return headers


def _group_into_bands(headers):
    """Group header words into rows (bands) by y-proximity - each band is one
    header line that may contain several tables side by side."""
    headers = sorted(headers, key=lambda w: w["top"])
    bands = []
    for w in headers:
        for band in bands:
            if abs(band[0]["top"] - w["top"]) < 3:
                band.append(w)
                break
        else:
            bands.append([w])
    return bands


def _split_band_into_tables(band):
    """Split one header band into groups of 3 (dep/mid/arr) using x-gaps."""
    band = sorted(band, key=lambda w: w["x0"])
    groups, cur = [], [band[0]]
    for prev, w in zip(band, band[1:]):
        if w["x0"] - prev["x1"] > 40:  # big x gap => new table
            groups.append(cur)
            cur = [w]
        else:
            cur.append(w)
    groups.append(cur)
    return [g[:3] for g in groups if len(g) >= 3]


STACKED_LINE_GAP = 20


def _extract_date_declarations(words):
    """Finds date declarations and classifies each as "regular" (has a range
    marker "～"/"〜"/"~" -> dayType + validFrom/validTo) or "specific" (no
    range marker -> specificFrom/specificTo). This is what distinguishes a
    semester timetable from a one-off event, not the "運行" suffix or any
    day-of-week label nearby (both appear on either kind of PDF).

    Dates on directly stacked lines ("12月22日運行" / "01月04日運行") belong to
    one declaration and are merged.

    Returns dicts sorted by y: {y, kind, segments, calendar_year}.
    """
    decls = []
    for w in words:
        text = RE_SUSPENSION_NOTE.sub("", _to_halfwidth_digits(w["text"]))
        segments = _parse_date_segments(text)
        if not segments:
            continue
        if "運休" in text:
            if "運行" in text:
                raise ValueError(f"cannot separate running and suspended dates: {text}")
            continue
        kind = "regular" if RE_RANGE_MARK.search(text) else "specific"
        m = RE_CALENDAR_YEAR.search(text)
        decls.append({
            "y": w["top"],
            "x0": w["x0"],
            "kind": kind,
            "segments": segments,
            "calendar_year": int(m.group(1)) if m else None,
        })
    decls.sort(key=lambda d: d["y"])

    merged = []
    for d in decls:
        prev = merged[-1] if merged else None
        if (
            prev is not None
            and prev["kind"] == d["kind"] == "specific"
            and d["calendar_year"] is None
            and 0 < d["y"] - prev["y"] <= STACKED_LINE_GAP
            and abs(d["x0"] - prev["x0"]) < 5
        ):
            prev["segments"] = prev["segments"] + d["segments"]
            prev["y"] = d["y"]
        else:
            merged.append(d)
    return merged


def _extract_year_declarations(words):
    decls = []
    for w in words:
        text = _to_halfwidth_digits(w["text"])
        fiscal = RE_FISCAL_YEAR.search(text)
        m = fiscal or RE_BARE_YEAR.match(text)
        if m:
            decls.append({"y": w["top"], "year": int(m.group(1)), "fiscal": bool(fiscal)})
    decls.sort(key=lambda d: d["y"])
    return decls


RE_FILENAME_YYMMDD = re.compile(r"^(\d{2})(\d{2})(\d{2})")


def _year_from_filename(pdf_path, expected_month):
    """Fallback year source for PDFs with no "YYYY年度" text (e.g.
    260912.pdf). Files are named "YYMMDD[...].pdf" by the university itself,
    so this isn't a guess - but only trust it if the month matches what the
    PDF's own text states, and never invent a year from nothing (PR #197).
    """
    m = RE_FILENAME_YYMMDD.match(os.path.basename(pdf_path))
    if not m:
        return None
    yy, mm, _dd = (int(g) for g in m.groups())
    if mm != expected_month:
        return None
    return 2000 + yy


def _resolve_year(date_decl, year_decls, pdf_path):
    """Calendar year of the declaration's first date, or None if the PDF does
    not settle it (PR #197: never guess a year)."""
    if date_decl["calendar_year"] is not None:
        return date_decl["calendar_year"]

    first_month = date_decl["segments"][0][0][0]
    year_decl = _nearest_before(year_decls, date_decl["y"] + 0.5)
    if year_decl is not None:
        if first_month >= 4:
            return year_decl["year"]
        if year_decl["fiscal"]:
            return year_decl["year"] + 1  # Jan-Mar belong to the previous fiscal year
        # A bare "2026" over January dates could mean either year.
        return None

    year = _year_from_filename(pdf_path, first_month)
    if year is not None:
        print(
            f"注記: {os.path.basename(pdf_path)} に年の記載が無いため、"
            f"ファイル名から年 {year} を補完しました",
            file=sys.stderr,
        )
    return year


def _includes_weekend(date_from, date_to):
    day = datetime.date.fromisoformat(date_from)
    end = datetime.date.fromisoformat(date_to)
    while day <= end:
        if day.weekday() >= 5:
            return True
        day += datetime.timedelta(days=1)
    return False


def _center_y(obj):
    return (obj["top"] + obj["bottom"]) / 2


def _find_braces(page):
    """Curly braces ("}") drawn between the time columns and the notes.

    A brace is a 7-point path; the rounded table borders, the only other tall
    narrow curves in these PDFs, have 5 points.
    """
    return [
        c for c in page.curves
        if len(c["pts"]) == 7 and c["height"] > 12 and c["width"] < 12
    ]


def _on_demand_shuttles(braces, dep_words, note_words):
    """Shuttles that run in addition to the printed times, "as needed".

    They are written as a brace spanning ordinary rows plus a note such as
    "状況によりシャトル運行（約3～5分間隔）". A brace around a "～" row is not one
    of these: there the shuttle replaces the printed times.

    Returns [(first_row, last_row, note_words)].
    """
    shuttles = []
    for brace in braces:
        def inside(w):
            return brace["top"] <= _center_y(w) <= brace["bottom"]

        rows = [i for i, w in enumerate(dep_words) if inside(w)]
        if len(rows) < 2 or any(dep_words[i]["text"] == TILDE for i in rows):
            continue
        notes = [w for w in note_words if inside(w) and w["x0"] >= brace["x0"]]
        if not any(SHUTTLE_LABEL in w["text"] for w in notes):
            continue
        notes.sort(key=lambda w: (w["top"], w["x0"]))
        shuttles.append((rows[0], rows[-1], notes))
    return sorted(shuttles, key=lambda s: s[0])


def _shuttle_note(tilde_word, tilde_words, note_words):
    """Text of the note column that describes one "～" row, and the words that
    belong to the row (a superset of the ones in the text)."""
    def distance(note, tilde):
        return abs(note["top"] - tilde["top"])

    nearby = [
        nw for nw in note_words
        if tilde_word["top"] - 9 <= nw["top"] <= tilde_word["bottom"] + 16
        and all(distance(nw, tilde_word) <= distance(nw, o) for o in tilde_words)
    ]
    # An interval printed on the row itself is complete; anything around it
    # describes other rows.
    chosen = nearby
    same_line = [nw for nw in nearby if distance(nw, tilde_word) < 4]
    if any(RE_NUMERIC_INTERVAL.search(_to_halfwidth_digits(nw["text"])) for nw in same_line):
        chosen = same_line
    chosen = sorted(chosen, key=lambda w: (w["top"], w["x0"]))
    return "".join(w["text"] for w in chosen), nearby


def _extract_daytype_declarations(words):
    decls = []
    for w in words:
        dt = _classify_daytype(w["text"])
        if dt:
            decls.append({"y": w["top"], "dayType": dt})
    decls.sort(key=lambda d: d["y"])
    return decls


def _extract_station_labels(words):
    labels = []
    for w in words:
        m = RE_STATION.search(w["text"])
        if m:
            labels.append({"y": w["top"], "x0": w["x0"], "x1": w["x1"], "name": m.group(1)})
    labels.sort(key=lambda label: label["y"])
    return labels


def _nearest_before(decls, y, key="y"):
    """Last entry in a y-sorted list with key <= y (small tolerance for
    same-line declarations), or None."""
    result = None
    for d in decls:
        if d[key] <= y + 0.5:
            result = d
        else:
            break
    return result


def _nearest_station(labels, table_y, x0, x1):
    best = None
    for label in labels:
        if label["y"] > table_y + 0.5:
            break
        if label["x1"] <= x0 or label["x0"] >= x1:
            continue
        best = label
    return best


def _fmt_date(year, month, day):
    return f"{year:04d}-{month:02d}-{day:02d}"


def _dates_with_rollover(year, segments):
    """Stamps a year onto each (month, day), carrying to the next year when the
    month goes backwards. "12月28日～1月5日運行" otherwise yields from > to, which
    Validate rejects - the winter timetable would simply fail to generate.
    """
    out = []
    prev_month = None
    for segment in segments:
        pair = []
        for month, day in segment:
            if prev_month is not None and month < prev_month:
                year += 1
            prev_month = month
            pair.append(_fmt_date(year, month, day))
        out.append((pair[0], pair[1]))
    return out


def extract_tables(pdf_path, notices=None):
    """Returns a list of per-table dicts with both the debug/geometry fields
    (page, header_x, header_y, y_upper, row_count, warning) and the
    ExtractedTable-contract fields (stationName, dayType, specificFrom/To,
    validFrom/To, rows, onDemand).

    Shuttle notes that could not be turned into data are described in
    `notices`, so they do not disappear silently.
    """
    if notices is None:
        notices = []
    results = []
    with pdfplumber.open(pdf_path) as pdf:
        for page_index, page in enumerate(pdf.pages):
            words = page.extract_words()
            page_bottom = page.height
            page_width = page.width

            headers = _find_header_words(words)
            if not headers:
                continue
            bands = _group_into_bands(headers)

            # Build the full table list first so each table's bounds can be
            # derived from every other table's position.
            tables = []
            for band in bands:
                for g in _split_band_into_tables(band):
                    header_y = g[0]["top"]
                    col_ranges = []
                    for idx, w in enumerate(g):
                        cx0 = w["x0"] - 5
                        cx1 = (g[idx + 1]["x0"] - 2) if idx + 1 < len(g) else w["x0"] + 40
                        col_ranges.append((cx0, cx1))
                    table_x0 = col_ranges[0][0]
                    table_x1 = col_ranges[-1][1]
                    tables.append({
                        "page": page_index + 1,
                        "header_x": [w["x0"] for w in g],
                        "header_y": header_y,
                        "col_ranges": col_ranges,
                        "x_range": (table_x0, table_x1),
                    })

            # Each table's y-window ends at the nearest header below it that
            # overlaps in x; its note ("備考") column ends at the nearest
            # table starting to its right. Both are nearest-neighbour
            # boundaries, never hardcoded coordinates.
            for t in tables:
                tx0, tx1 = t["x_range"]
                y_candidates = [
                    o["header_y"] for o in tables
                    if o is not t and o["header_y"] > t["header_y"]
                    and not (o["x_range"][1] <= tx0 or o["x_range"][0] >= tx1)
                ]
                t["y_upper"] = min(y_candidates) if y_candidates else page_bottom

                note_candidates = [
                    o["x_range"][0] for o in tables
                    if o is not t and o["x_range"][0] > tx1
                ]
                t["note_x_range"] = (tx1 - 8, min(note_candidates) if note_candidates else page_width)

            date_decls = _extract_date_declarations(words)
            year_decls = _extract_year_declarations(words)
            daytype_decls = _extract_daytype_declarations(words)
            station_labels = _extract_station_labels(words)
            braces = _find_braces(page)
            used_notes = set()  # id() of the words that ended up in the data

            for t in tables:
                col_words = [[], [], []]
                note_words = []
                note_x0, note_x1 = t["note_x_range"]
                for w in words:
                    wy = w["top"]
                    # Tight buffer to skip the header row - some PDFs pack
                    # the first data row as close as ~5pt below it.
                    if not (t["header_y"] + 2 < wy < t["y_upper"] - 1):
                        continue
                    text = w["text"]
                    if TIME_RE.match(text) or text == TILDE:
                        for ci, (cx0, cx1) in enumerate(t["col_ranges"]):
                            if cx0 <= w["x0"] < cx1:
                                col_words[ci].append(w)
                                break
                    elif note_x0 <= w["x0"] < note_x1:
                        note_words.append(w)

                for c in col_words:
                    c.sort(key=lambda w: w["top"])

                lens = [len(c) for c in col_words]
                warn = f"column length mismatch {lens}" if len(set(lens)) != 1 else None
                n = min(lens) if lens else 0

                rows = []
                tilde_words = [w for w in col_words[0] if w["text"] == TILDE]
                for i in range(n):
                    dep_w, mid_w, arr_w = col_words[0][i], col_words[1][i], col_words[2][i]
                    row = [dep_w["text"], mid_w["text"], arr_w["text"]]
                    if dep_w["text"] == TILDE:
                        note, row_notes = _shuttle_note(dep_w, tilde_words, note_words)
                        used_notes.update(id(w) for w in row_notes)
                        row.append(note)
                    rows.append(row)

                on_demand = []
                table_braces = [
                    b for b in braces
                    if note_x0 <= b["x1"] < note_x1 and t["header_y"] < _center_y(b) < t["y_upper"]
                ]
                for first, last, shuttle_notes in _on_demand_shuttles(
                        table_braces, col_words[0][:n], note_words):
                    note = "".join(w["text"] for w in shuttle_notes)
                    # Serving this on every date of the table would be wrong.
                    if RE_NOTE_DATE.search(_to_halfwidth_digits(note)):
                        continue
                    used_notes.update(id(w) for w in shuttle_notes)
                    on_demand.append({"rows": [rows[first], rows[last]], "note": note})

                station = _nearest_station(station_labels, t["header_y"], t["x_range"][0], t["x_range"][1])
                station_name = station["name"] if station else ""

                day_type = ""
                # (specificFrom, specificTo, validFrom, validTo, validPeriods)
                periods = [("", "", "", "", [])]

                date_decl = _nearest_before(date_decls, t["header_y"])
                if date_decl is not None:
                    year = _resolve_year(date_decl, year_decls, pdf_path)
                    if year is not None:
                        dates = _dates_with_rollover(year, date_decl["segments"])
                        dt_decl = _nearest_before(daytype_decls, t["header_y"])
                        if date_decl["kind"] == "regular" and dt_decl is None:
                            # The API matches an empty dayType to no day at
                            # all, so these can only be served by date - which
                            # is unsafe if the range covers a weekend.
                            if any(_includes_weekend(f, t2) for f, t2 in dates):
                                raise ValueError(
                                    f"no dayType declared for a period covering a weekend: {dates}")
                            periods = [(f, t2, "", "", []) for f, t2 in dates]
                        elif date_decl["kind"] == "specific":
                            # Disjoint one-off dates become one table each, so
                            # each gets its own service file and period.
                            periods = [(f, t2, "", "", []) for f, t2 in dates]
                        else:
                            # A dayType schedule keeps one table: dropping
                            # dayType here would let a Saturday timetable run
                            # on weekdays. The gaps go into validPeriods.
                            periods = [(
                                "", "", dates[0][0], dates[-1][1],
                                [{"from": f, "to": t2} for f, t2 in dates] if len(dates) > 1 else [],
                            )]
                            day_type = dt_decl["dayType"]

                for specific_from, specific_to, valid_from, valid_to, valid_periods in periods:
                    results.append({
                        "page": t["page"],
                        "header_x": t["header_x"],
                        "header_y": t["header_y"],
                        "y_upper": t["y_upper"],
                        "row_count": len(rows),
                        "warning": warn,
                        "stationName": station_name,
                        "dayType": day_type,
                        "specificFrom": specific_from,
                        "specificTo": specific_to,
                        "validFrom": valid_from,
                        "validTo": valid_to,
                        "validPeriods": valid_periods,
                        "rows": rows,
                        "onDemand": on_demand,
                    })

            for w in words:
                if (SHUTTLE_LABEL in w["text"] and not RE_SHUTTLE_LEGEND.search(w["text"])
                        and id(w) not in used_notes):
                    notices.append(
                        f"p{page_index + 1} (x={w['x0']:.0f}, y={w['top']:.0f}) の"
                        f"「{w['text']}」を時刻表に反映できませんでした")
    return results


def to_extracted_data(tables, notices=()):
    """Converts extract_tables() output into the {"tables": [...], "warnings":
    [...], "notices": [...]} contract shape (see types.go's ExtractedData).
    Warnings reject the PDF; notices are only shown to the reviewer."""
    out_tables = []
    warnings = []
    for t in tables:
        if t["warning"]:
            warnings.append(f"{t['stationName'] or '(unknown station)'} p{t['page']}: {t['warning']}")
        out_tables.append({
            "stationName": t["stationName"],
            "dayType": t["dayType"],
            "specificFrom": t["specificFrom"],
            "specificTo": t["specificTo"],
            "validFrom": t["validFrom"],
            "validTo": t["validTo"],
            "validPeriods": t["validPeriods"],
            "segments": [{"type": "fixed", "rows": t["rows"]}] + [
                {"type": "shuttle", "onDemand": True, **s} for s in t["onDemand"]
            ],
        })
    if not out_tables:
        warnings.append("no tables detected")
    return {"tables": out_tables, "warnings": warnings, "notices": list(notices)}


def main():
    if len(sys.argv) != 2:
        print("usage: geo_extract.py <pdf_path>", file=sys.stderr)
        sys.exit(2)
    path = sys.argv[1]
    try:
        notices = []
        tables = extract_tables(path, notices)
        data = to_extracted_data(tables, notices)
    except Exception as e:  # noqa: BLE001 - surfaced to Go as a non-zero exit
        print(f"geo_extract failed on {path}: {e}", file=sys.stderr)
        sys.exit(1)
    json.dump(data, sys.stdout, ensure_ascii=False, indent=2)
    print()


if __name__ == "__main__":
    main()
