package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	timetablePageURL = "https://www.teu.ac.jp/access/hachioji.html"
	stateFileName    = ".fetch-state.json"
	// The site answers 403 to Go's default User-Agent.
	userAgent = "timetable-sync/1.0"
)

var httpClient = &http.Client{Timeout: 30 * time.Second}

type PDFState struct {
	Title        string `json:"title"`
	SHA256       string `json:"sha256"`
	DownloadedAt string `json:"downloadedAt"`
}

type FetchState struct {
	PDFs map[string]PDFState `json:"pdfs"` // keyed by PDFLink.Key
}

type PDFLink struct {
	URL      string // absolute URL
	Key      string // stable identity, without the display-name query parameter
	Filename string
	Title    string
}

// The site serves PDFs as /albums/abm.php?d=609&f=abm00007092.pdf&n=<display name>.
const pdfDownloadPath = "/albums/abm.php"

var (
	reAnchor     = regexp.MustCompile(`(?s)<a\s[^>]*?\bhref="([^"]+)"[^>]*>(.*?)</a>`)
	reAttachSize = regexp.MustCompile(`(?s)<span class="cp-attach-content">.*?</span>`)
	reTag        = regexp.MustCompile(`<[^>]+>`)
)

type DownloadedPDF struct {
	Path   string
	Title  string
	URL    string // absolute URL on the university's site
	RelURL string // key used in .fetch-state.json
	SHA256 string
}

func runFetch(args []string) {
	outputDir := "downloaded"
	for i, a := range args {
		if a == "--output" && i+1 < len(args) {
			outputDir = args[i+1]
		}
	}

	newFiles, skipped, failed, err := fetchNewPDFs(outputDir)
	if err != nil {
		log.Fatalf("fetch 失敗: %v", err)
	}

	fmt.Printf("\nダウンロード: %d 件 / スキップ: %d 件 / 失敗: %d 件\n", len(newFiles), skipped, failed)
	fmt.Printf("保存先: %s\n", outputDir)
	if failed > 0 {
		os.Exit(1)
	}
}

// fetchNewPDFs は新規・更新 PDF をダウンロードし、そのパス一覧を返す。
// failed はページに載っているのに取得・保存できなかった件数。
func fetchNewPDFs(outputDir string) (newFiles []DownloadedPDF, skipped, failed int, err error) {
	if err = os.MkdirAll(outputDir, 0755); err != nil {
		return nil, 0, 0, fmt.Errorf("出力ディレクトリ作成失敗: %w", err)
	}

	links, err := scrapePDFLinks()
	if err != nil {
		return nil, 0, 0, fmt.Errorf("ページ取得失敗: %w", err)
	}
	log.Printf("PDF リンク検出: %d 件", len(links))

	stateFile := filepath.Join(outputDir, stateFileName)
	state := loadFetchState(stateFile)

	for _, link := range links {
		filename := link.Filename
		outPath := filepath.Join(outputDir, filename)

		data, dlErr := downloadFile(link.URL)
		if dlErr != nil {
			log.Printf("ダウンロード失敗 %s: %v", link.URL, dlErr)
			failed++
			continue
		}

		hash := sha256sum(data)
		prev, known := state.PDFs[link.Key]

		if known && prev.SHA256 == hash {
			log.Printf("変更なし: %s", filename)
			skipped++
			continue
		}

		if writeErr := os.WriteFile(outPath, data, 0644); writeErr != nil {
			log.Printf("保存失敗 %s: %v", outPath, writeErr)
			failed++
			continue
		}

		action := "新規"
		if known {
			action = "更新"
		}
		fmt.Printf("  [%s] %s  (%s)\n", action, filename, link.Title)
		newFiles = append(newFiles, DownloadedPDF{
			Path:   outPath,
			Title:  link.Title,
			URL:    link.URL,
			RelURL: link.Key,
			SHA256: hash,
		})
	}

	return newFiles, skipped, failed, nil
}

// RecordProcessed marks a PDF as handled in .fetch-state.json. An entry here
// means "this PDF was turned into service data", nothing weaker: fetchNewPDFs
// skips anything already recorded, so writing one before extraction succeeds
// loses that timetable for good (this is how 260627.pdf and 260912.pdf
// disappeared). Only sync may call this, and only after generation.
func RecordProcessed(outputDir string, pdf DownloadedPDF) {
	stateFile := filepath.Join(outputDir, stateFileName)
	state := loadFetchState(stateFile)
	state.PDFs[pdf.RelURL] = PDFState{
		Title:        pdf.Title,
		SHA256:       pdf.SHA256,
		DownloadedAt: time.Now().Format(time.RFC3339),
	}
	if err := saveFetchState(stateFile, state); err != nil {
		log.Printf("状態ファイル保存失敗: %v", err)
	}
}

func scrapePDFLinks() ([]PDFLink, error) {
	body, err := downloadFile(timetablePageURL)
	if err != nil {
		return nil, fmt.Errorf("HTTP GET 失敗: %w", err)
	}
	return parsePDFLinks(string(body))
}

// parsePDFLinks extracts timetable PDF links from the access page. Finding none
// is an error: the site moving looks exactly like "no updates" otherwise, and
// the existing timetables then expire unnoticed (December 2026).
func parsePDFLinks(page string) ([]PDFLink, error) {
	base, err := url.Parse(timetablePageURL)
	if err != nil {
		return nil, err
	}

	var links []PDFLink
	seen := map[string]bool{}
	for _, m := range reAnchor.FindAllStringSubmatch(removeHTMLComments(page), -1) {
		u, err := base.Parse(html.UnescapeString(m[1]))
		if err != nil || u.Host != base.Host || u.Path != pdfDownloadPath {
			continue
		}
		file := filepath.Base(u.Query().Get("f"))
		title := strings.TrimSpace(html.UnescapeString(reTag.ReplaceAllString(reAttachSize.ReplaceAllString(m[2], ""), "")))
		if !strings.HasSuffix(file, ".pdf") || !strings.Contains(title, "時刻表") {
			continue
		}
		key := fmt.Sprintf("%s?d=%s&f=%s", u.Path, u.Query().Get("d"), file)
		if seen[key] {
			continue
		}
		seen[key] = true
		links = append(links, PDFLink{URL: u.String(), Key: key, Filename: file, Title: title})
	}
	if len(links) == 0 {
		return nil, fmt.Errorf("時刻表PDFのリンクが見つかりません。サイト構成が変わった可能性があります: %s", timetablePageURL)
	}
	return links, nil
}

// removeHTMLComments は <!-- ... --> を除去する
var reComment = regexp.MustCompile(`(?s)<!--.*?-->`)

func removeHTMLComments(page string) string {
	return reComment.ReplaceAllString(page, "")
}

const maxBodyBytes = 50 * 1024 * 1024 // 50 MB

func downloadFile(target string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBodyBytes {
		return nil, fmt.Errorf("ファイルサイズが %d MB を超えています", maxBodyBytes/1024/1024)
	}
	return data, nil
}

func sha256sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func loadFetchState(path string) FetchState {
	state := FetchState{PDFs: map[string]PDFState{}}
	data, err := os.ReadFile(path)
	if err != nil {
		return state
	}
	_ = json.Unmarshal(data, &state)
	if state.PDFs == nil {
		state.PDFs = map[string]PDFState{}
	}
	return state
}

func saveFetchState(path string, state FetchState) error {
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
