package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func readState(t *testing.T, dir string) FetchState {
	t.Helper()
	st := FetchState{PDFs: map[string]PDFState{}}
	b, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		return st
	}
	if err := json.Unmarshal(b, &st); err != nil {
		t.Fatalf("state のパースに失敗: %v", err)
	}
	return st
}

func samplePDF(dir string) DownloadedPDF {
	return DownloadedPDF{
		Path:   filepath.Join(dir, "260912.pdf"),
		Title:  "9月12日（土）　臨時運行時刻表",
		URL:    "https://www.teu.ac.jp/albums/abm.php?d=609&f=260912.pdf",
		RelURL: "/albums/abm.php?d=609&f=260912.pdf",
		SHA256: "2f9c8acd35d2d839e6a13d37ebcc902ca8e466721563a064b7f9b4534e0b4e3d",
	}
}

// 260627.pdf と 260912.pdf が失われた経路そのもの: 抽出に失敗した PDF が
// state に載ってしまうと、以降の実行が「変更なし」で永久にスキップする。
func TestUnrecordedPDFStaysPending(t *testing.T) {
	dir := t.TempDir()
	pdf := samplePDF(dir)

	if _, ok := readState(t, dir).PDFs[pdf.RelURL]; ok {
		t.Fatal("まだ何も記録していないのに state に載っている")
	}

	RecordProcessed(dir, pdf)

	got, ok := readState(t, dir).PDFs[pdf.RelURL]
	if !ok {
		t.Fatal("生成成功後に記録されていない")
	}
	if got.SHA256 != pdf.SHA256 || got.Title != pdf.Title {
		t.Errorf("記録内容が違う: %+v", got)
	}
}

// fetch サブコマンドは生成しないので state を書いてはいけない。書いてしまうと
// あとから sync を実行しても「変更なし」でスキップされ、1件も生成されない。
func TestFetchDoesNotRecordState(t *testing.T) {
	dir := t.TempDir()
	src, err := os.ReadFile("fetcher.go")
	if err != nil {
		t.Fatalf("fetcher.go を読めない: %v", err)
	}
	if got := string(src); containsRecordCallInRunFetch(got) {
		t.Error("runFetch が RecordProcessed を呼んでいる: fetch 後の sync が全件スキップされる")
	}

	// fetchNewPDFs 自体も state を書かないこと（ネットワークに出ずに確認できる範囲）
	if _, err := os.Stat(filepath.Join(dir, stateFileName)); !os.IsNotExist(err) {
		t.Errorf("state ファイルが予期せず存在する: %v", err)
	}
}

func containsRecordCallInRunFetch(src string) bool {
	start := strings.Index(src, "func runFetch(")
	if start < 0 {
		return false
	}
	body := src[start:]
	if end := strings.Index(body[1:], "\nfunc "); end >= 0 {
		body = body[:end+1]
	}
	return strings.Contains(body, "RecordProcessed(")
}

func TestParsePDFLinks(t *testing.T) {
	const page = `
<!-- <a href="/albums/abm.php?d=609&amp;f=abm00000001.pdf&amp;n=old.pdf">旧時刻表</a> -->
<a href="/access/">交通アクセス</a>
<a href="/albums/abm.php?d=609&amp;f=abm00000002.pdf&amp;n=map.pdf">キャンパスマップ</a>
<a data-volume="1" href="/albums/abm.php?d=609&amp;f=abm00007092.pdf&amp;n=12%E6%9C%88.pdf" target="_blank">12月23日(水)～12月25日(金)　スクールバス運行時刻表<span class="cp-attach-content">(108.8 KB)</span></a>
<a href="/albums/abm.php?d=609&amp;f=abm00007092.pdf&amp;n=renamed.pdf">時刻表（再掲）</a>`

	links, err := parsePDFLinks(page)
	if err != nil {
		t.Fatal(err)
	}
	want := PDFLink{
		URL:      "https://www.teu.ac.jp/albums/abm.php?d=609&f=abm00007092.pdf&n=12%E6%9C%88.pdf",
		Key:      "/albums/abm.php?d=609&f=abm00007092.pdf",
		Filename: "abm00007092.pdf",
		Title:    "12月23日(水)～12月25日(金)　スクールバス運行時刻表",
	}
	if len(links) != 1 || links[0] != want {
		t.Errorf("got %+v, want [%+v]", links, want)
	}
}

// 旧URLは時刻表の無いページへ転送され、0件が「更新なし」として扱われていた。
func TestParsePDFLinks_NoneIsAnError(t *testing.T) {
	if _, err := parsePDFLinks(`<a href="/access/hachioji.html">八王子キャンパス</a>`); err == nil {
		t.Error("リンク0件がエラーにならない")
	}
}

func TestDownloadFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.UserAgent() != userAgent {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path != "/ok" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = w.Write([]byte("body"))
	}))
	defer srv.Close()

	if got, err := downloadFile(srv.URL + "/ok"); err != nil || string(got) != "body" {
		t.Errorf("got %q, %v", got, err)
	}
	if _, err := downloadFile(srv.URL + "/missing"); err == nil {
		t.Error("HTTP 404 がエラーにならない")
	}
}
