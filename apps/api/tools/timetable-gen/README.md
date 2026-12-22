# timetable-gen

東京工科大学スクールバスの時刻表 PDF を解析し、API が読み込む JSON ファイルを自動生成するツールです。

## 概要

TUT 公式サイトから時刻表 PDF を取得し、PDF の文字レイヤーから座標ベースで時刻データを抽出して `data/services/` に JSON を出力します。毎日 GitHub Actions が自動実行し、PDF の更新があれば PR を作成します。

外部 API には一切依存しません（LLM も API キーも不要）。抽出は `extractor/geo_extract.py`（pdfplumber）が担当します。

## セットアップ

```bash
cd apps/api/tools/timetable-gen
pip install -r extractor/requirements.txt
go build .
```

## 使い方

### PDF から手動生成

```bash
go run . --pdf path/to/timetable.pdf
```

有効期間を明示する場合:

```bash
go run . --pdf timetable.pdf --from 2026-04-07 --to 2026-07-29
```

### TUT サイトから PDF を取得

```bash
go run . fetch
```

新規・更新 PDF のみダウンロードします（SHA256 による差分検知）。

### フェッチ〜生成〜アーカイブを一括実行

```bash
go run . sync
```

1. TUT サイトをスクレイプして新規・更新 PDF を取得
2. 新規 PDF ごとに JSON を生成して `data/services/` に出力
3. 期限切れ JSON を `archived/` に移動

時刻表 PDF のリンクが 1 件も見つからない場合はエラーで終了します（サイト移転を「更新なし」と取り違えないため）。取得先は `fetcher.go` の `timetablePageURL` です。

ローカル Docker の API を自動再起動する場合:

```bash
go run . sync --restart-api
```

### 生成済み JSON を確認

```bash
go run . view ../../data/services/
go run . view ../../data/services/hachioji-to-school-weekday-20260407.json
```

### 本番の時刻表がいつまであるか確認

```bash
go run . coverage --api https://tut-bus-api.hekuta.net
```

本番 API を見て、便がある最後の日を調べます。`.github/workflows/timetable-coverage.yml` が毎日実行し、残り 14 日を切ると週 1 回（月曜）、残り 3 日以下なら毎日 Discord に通知します。

### 生成した時刻表を表で確認

```bash
go run . summary ../../data/services/*.json
```

`sync` が作る PR の本文にもこの表が載ります。

## Taskfile から実行

```bash
task api:generate:timetable -- --pdf path/to/timetable.pdf
task api:generate:timetable -- sync
task api:generate:timetable -- view ../../data/services/
```

## 出力ファイル

### ファイル名・ID の形式

```
{from}-to-{to}-{daytype}-{validFrom}.json
例: hachioji-to-school-weekday-20260407.json
```

日付をIDに含めることで、学期をまたいだスケジュールが同一ディレクトリに共存できます。

### JSON 構造

```json
{
  "id": "hachioji-to-school-weekday-20260407",
  "name": "八王子駅 → 大学（八王子駅方面） (平日 2026-04-07〜)",
  "from": { "stopId": 1, "displayName": "八王子駅" },
  "to":   { "stopId": 3, "displayName": "大学（八王子駅方面）" },
  "direction": "inbound",
  "validityPeriods": [
    { "from": "2026-04-07", "to": "2026-07-29" }
  ],
  "segments": [
    {
      "segmentType": "fixed",
      "condition": { "type": "dayType", "value": "weekday" },
      "times": [
        { "departure": "7:30", "arrival": "7:48" }
      ]
    },
    {
      "segmentType": "shuttle",
      "condition": { "type": "dayType", "value": "weekday" },
      "startTime": "7:55",
      "endTime": "9:15",
      "interval": { "min": 3, "max": 5 }
    }
  ]
}
```

### アーカイブ

`sync` 実行時に `validityPeriods` の最大 `to` が当日より前のファイルは `archived/` へ自動移動されます。

## 処理の流れ

```
PDF
 └─ extractor/geo_extract.py  文字の座標から表を復元（時刻の列解釈はしない）
 └─ row_check.go  行の重複・時刻の単調性など内容の異常を検知
 └─ mapper.go     列インデックスを確定し ServiceData に変換
                  「～」行を検知してシャトル区間に分割
 └─ validator.go  必須フィールド・時刻形式をチェック
 └─ JSON 出力 → data/services/
```

抽出器の役割は **表の読み取り** のみです。どの列が出発・到着かの判断は Go コードが行います。

> **経緯**: 当初は Gemini に JSON 生成まで任せていましたが、列解釈まで AI 任せだと「出発・到着が逆になる」「時刻が抜ける」といった誤りを検証できませんでした。次に読み取りだけを Gemini に任せる形にし、最終的に PDF の文字レイヤーから座標で表を復元する方式へ移行しました。出力が決定的になり、API キーという個人資産への依存も無くなっています。

### 抽出器が出力する中間フォーマット

抽出器は以下のような `ExtractedData` 形式を返します。列の意味（どれが出発でどれが到着か）はまだ解釈されていません。

```json
{
  "tables": [
    {
      "stationName": "八王子みなみ野駅",
      "dayType": "weekday",
      "validFrom": "2026-04-07",
      "validTo": "2026-07-29",
      "segments": [
        {
          "type": "fixed",
          "rows": [
            ["7:29", "7:38", "7:45"],
            ["7:38", "7:47", "7:53"],
            ["～",   "～",   "～",   "約3〜5分間隔"],
            ["9:15", "9:24", "9:33"]
          ]
        }
      ]
    }
  ]
}
```

この中間データを `mapper.go` が受け取り、outbound / inbound の2つの `ServiceData` に変換します。

### 列の解釈

PDF の時刻表は常に 3 列構成です。Go コードが列インデックスを固定で割り当てます：

| 列 | 意味 |
|----|------|
| 列 0 | キャンパス発（大学の出発時刻） |
| 列 1 | 駅・会館（中間地点の時刻） |
| 列 2 | キャンパス着（大学への到着時刻） |

- **outbound（大学→駅）**: 列 0 が departure、列 1 が arrival
- **inbound（駅→大学）**: 列 1 が departure、列 2 が arrival

### シャトル運行の検出

朝のラッシュ時など「～ ～ ～」という区切り行がある区間はシャトル運行（短い間隔で折り返し運転）を表します。

**抽出の仕組み:**

1. 抽出器は「～」行を `["～", "～", "～", "約3〜5分間隔"]` の形で fixed rows に含めて出力する（4列目に間隔メモ）
2. mapper.go が「～」行を検出して前後の fixed 区間を分割
3. シャトル区間の `startTime` / `endTime` は前後の fixed 行の時刻から補完
4. `interval` は 4 列目の文字列（例: `"約3〜5分間隔"`）を正規表現でパース

**PDF 上の表示例:**

```
7:50  8:05  8:08
7:55  8:10  8:13
～    ～    ～    約3〜5分間隔
9:15  9:30  9:33
```

**生成される JSON:**

```json
{ "segmentType": "fixed",   "times": [{"departure":"7:50","arrival":"8:08"}, ...] },
{ "segmentType": "shuttle", "startTime": "7:55", "endTime": "9:15", "interval": {"min":3,"max":5} },
{ "segmentType": "fixed",   "times": [{"departure":"9:15","arrival":"9:33"}, ...] }
```

### 状況により運行される増便の検出

通常の時刻の横に波カッコ「}」と「状況によりシャトル運行（約3～5分間隔）」が書かれている区間は、時刻表の便に**加えて**運行される増便です。「～」行と違い、個別の時刻はそのまま有効です。

1. 抽出器は波カッコ（PDF の曲線）の縦の範囲に入る行の先頭と末尾を `onDemand` の区間として出力する
2. mapper.go が方向ごとの `startTime` / `endTime` を決め、固定便は残したまま `"onDemand": true` の shuttle セグメントを追加する

「8/3は状況により」のように一部の日だけに付く注記など、時刻表に反映できなかった「シャトル運行」は `要確認:` として出力され、自動更新 PR の確認事項に載ります。

## 自動同期（GitHub Actions）

`.github/workflows/timetable-sync.yml` が毎日 0:00 JST に実行されます。

1. TUT サイトをスクレイプ
2. 新規・更新 PDF があれば JSON を再生成
3. 生成物を `validate` で検証
4. 変更がある場合は `main` ブランチへの PR を自動作成

PR を `main` にマージすると `api-deploy.yml` がデプロイをトリガーし、`timetable-promote.yml` が `main` の内容を `dev` へ同期します。

外部 API を使わないため、登録が必要な Secrets は Discord 通知用の `DISCORD_WEBHOOK_URL` だけです。

## ディレクトリ構成

```
timetable-gen/
├── main.go        エントリポイント・サブコマンドルーティング
├── geo_extractor.go  抽出スクリプトの呼び出し・フォールバック判定
├── extractor/     座標ベース抽出（Python / pdfplumber）
├── mapper.go      列解釈・シャトル検知・ServiceData 変換
├── validator.go   生成 JSON のバリデーション
├── sync.go        sync サブコマンド実装
├── fetcher.go     TUT サイトスクレイプ・PDF ダウンロード
├── view.go        view サブコマンド実装
├── coverage.go    本番の時刻表の残り日数チェック
├── summary.go     PR 用の一覧表
├── config.go      駅情報・ID 生成ロジック
├── types.go       データ型定義
└── downloaded/    ダウンロード済み PDF キャッシュ（gitignore）
```
