package main

import (
	"archive/zip"
	"bufio"
	"bytes"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/PuerkitoBio/goquery"
	"github.com/spf13/cobra"
)

var (
	retryURLRegex = regexp.MustCompile(`"retry_url":"([^"]*)"`)
	formats       = map[string]string{
		"FLAC":   "flac",
		"V0MP3":  "mp3-v0",
		"320MP3": "mp3-320",
		"AAC":    "aac-hi",
		"Ogg":    "vorbis",
		"ALAC":   "alac",
		"WAV":    "wav",
		"AIFF":   "aiff-lossless",
	}
	ciphers = []uint16{
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_RSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305,
		tls.TLS_ECDHE_RSA_WITH_CHACHA20_POLY1305,
	}
)

type albumInfo struct {
	tralbumData  map[string]interface{}
	headData     map[string]interface{}
	isDownloaded bool
	fileName     string
}

type labelRelease struct {
	typ    string
	id     int
	url    string
	bandID int
}

type downloadResult struct {
	fileName string
	itemType string
	itemID   int
}

func out(format string, a ...any) {
	fmt.Fprintf(os.Stderr, format, a...)
}

func albumTitle(td map[string]interface{}) string {
	artist := ""
	if a, ok := td["artist"].(string); ok {
		artist = a
	}
	title := ""
	if t, ok := td["current"].(map[string]interface{}); ok {
		title, _ = t["title"].(string)
	}
	if artist != "" && title != "" {
		return artist + " \u2014 " + title
	}
	if title != "" {
		return title
	}
	if u, ok := td["url"].(string); ok {
		return u
	}
	return "unknown"
}

type httpClient struct {
	client *http.Client
}

func newHTTPClient(cookiesFile, identity string) *httpClient {
	jar, _ := cookiejar.New(nil)
	c := &http.Client{
		Jar: jar,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				CipherSuites: ciphers,
				MinVersion:   tls.VersionTLS12,
			},
			MaxIdleConns:        16,
			MaxIdleConnsPerHost: 16,
			IdleConnTimeout:     90 * time.Second,
		},
		Timeout: 5 * time.Minute,
	}
	h := &httpClient{client: c}
	if cookiesFile != "" {
		h.loadCookies(cookiesFile)
	}
	if identity != "" {
		u, _ := url.Parse("https://bandcamp.com")
		c.Jar.SetCookies(u, []*http.Cookie{
			{Name: "identity", Value: identity, Domain: ".bandcamp.com", Path: "/"},
		})
	}
	return h
}

const userAgent = "Mozilla/5.0 (X11; Linux x86_64; rv:109.0) Gecko/20100101 Firefox/115.0"

func (h *httpClient) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("User-Agent", userAgent)
	var lastErr error
	for attempt := 0; attempt <= 10; attempt++ {
		if attempt > 0 {
			d := time.Duration(attempt) * 10 * time.Second
			if d > 60*time.Second {
				d = 60 * time.Second
			}
			time.Sleep(d)
		}
		resp, err := h.client.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		if resp.StatusCode >= 500 {
			resp.Body.Close()
			lastErr = fmt.Errorf("server error: %d", resp.StatusCode)
			continue
		}
		return resp, nil
	}
	return nil, fmt.Errorf("max retries: %w", lastErr)
}

func (h *httpClient) get(url string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	return h.do(req)
}

func (h *httpClient) postForm(url string, data url.Values) (*http.Response, error) {
	resp, err := h.client.PostForm(url, data)
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (h *httpClient) postJSON(url string, body []byte) (*http.Response, error) {
	req, err := http.NewRequest("POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "application/json")
	return h.client.Do(req)
}

func (h *httpClient) getStream(url string) (*http.Response, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", userAgent)
	return h.client.Do(req)
}

func (h *httpClient) loadCookies(path string) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || line[0] == '#' {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) < 7 {
			continue
		}
		domain := parts[0]
		if strings.HasPrefix(domain, "#HttpOnly_") {
			domain = domain[len("#HttpOnly_"):]
		}
		u, _ := url.Parse("https://" + domain)
		h.client.Jar.SetCookies(u, []*http.Cookie{{
			Name:  parts[5],
			Value: parts[6],
		}})
	}
}

func (h *httpClient) getDoc(rawurl string) (*goquery.Document, error) {
	resp, err := h.get(rawurl)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	return goquery.NewDocumentFromReader(resp.Body)
}

func getAlbumInfo(doc *goquery.Document) (*albumInfo, error) {
	tralbumStr, ok := doc.Find("script[data-tralbum]").Attr("data-tralbum")
	if !ok {
		return nil, fmt.Errorf("no tralbum data")
	}
	var td map[string]interface{}
	if err := json.Unmarshal([]byte(tralbumStr), &td); err != nil {
		return nil, err
	}
	headStr := doc.Find("head > script[type='application/ld+json']").Text()
	var hd map[string]interface{}
	if err := json.Unmarshal([]byte(headStr), &hd); err != nil {
		return nil, err
	}
	return &albumInfo{tralbumData: td, headData: hd}, nil
}

func getLabelInfo(doc *goquery.Document) (string, []labelRelease, error) {
	bandStr, ok := doc.Find("script[data-band]").Attr("data-band")
	if !ok {
		return "", nil, fmt.Errorf("no data-band")
	}
	var bd map[string]interface{}
	if err := json.Unmarshal([]byte(bandStr), &bd); err != nil {
		return "", nil, err
	}
	localURL, _ := bd["local_url"].(string)
	bandName, _ := bd["name"].(string)

	var releases []labelRelease
	doc.Find("ol#music-grid li").Each(func(_ int, s *goquery.Selection) {
		if strings.Contains(s.AttrOr("style", ""), "display:none") {
			return
		}
		itemID, _ := s.Attr("data-item-id")
		parts := strings.SplitN(itemID, "-", 2)
		if len(parts) < 2 {
			return
		}
		id, _ := strconv.Atoi(parts[1])
		bandID, _ := strconv.Atoi(s.AttrOr("data-band-id", "0"))
		href := s.Find("a").AttrOr("href", "")
		releases = append(releases, labelRelease{typ: parts[0], id: id, url: href, bandID: bandID})
	})

	grid := doc.Find("ol#music-grid")
	if ci := grid.AttrOr("data-client-items", ""); ci != "" {
		var items []map[string]interface{}
		if err := json.Unmarshal([]byte(html.UnescapeString(ci)), &items); err == nil {
			for _, it := range items {
				if it["filtered"] != nil {
					continue
				}
				pu, _ := it["page_url"].(string)
				if pu == "" {
					continue
				}
				rel := labelRelease{url: pu}
				if t, ok := it["type"].(string); ok {
					rel.typ = t
				}
				if id, ok := it["id"].(float64); ok {
					rel.id = int(id)
				}
				if bid, ok := it["band_id"].(float64); ok {
					rel.bandID = int(bid)
				}
				releases = append(releases, rel)
			}
		}
	}

	for i := range releases {
		if strings.HasPrefix(releases[i].url, "/") {
			releases[i].url = localURL + releases[i].url
		}
	}
	return bandName, releases, nil
}

const chunkSize = 1024 * 1024

func doDownload(h *httpClient, rawURL, dir string) (string, error) {
	resp, err := h.getStream(rawURL)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}

	fileName := extractFilename(resp)
	fpath := filepath.Join(dir, fileName)
	f, err := os.Create(fpath)
	if err != nil {
		return "", err
	}
	defer f.Close()

	total := resp.ContentLength
	written := int64(0)
	buf := make([]byte, chunkSize)
	lastProg := time.Now()

	for {
		n, rerr := resp.Body.Read(buf)
		if n > 0 {
			f.Write(buf[:n])
			written += int64(n)
			if time.Since(lastProg) > 400*time.Millisecond || rerr != nil {
				if total > 0 {
					pct := float64(written) / float64(total)
					barWidth := 30
					filled := int(pct * float64(barWidth))
					if filled > barWidth {
						filled = barWidth
					}
					bar := strings.Repeat("\u2588", filled) + strings.Repeat("\u2591", barWidth-filled)
					out("\r  %s %3.0f%%  %.1f / %.1f MB", bar, pct*100,
						float64(written)/1048576, float64(total)/1048576)
				} else {
					out("\r  %.1f MB downloaded", float64(written)/1048576)
				}
				lastProg = time.Now()
			}
		}
		if rerr != nil {
			if rerr == io.EOF {
				break
			}
			return "", rerr
		}
	}

	out("\r\x1b[K")
	return fpath, nil
}

func extractFilename(resp *http.Response) string {
	cd := resp.Header.Get("Content-Disposition")
	if cd != "" {

		if i := strings.Index(cd, "filename*=UTF-8''"); i > -1 {
			val := cd[i+16:]
			if j := strings.IndexAny(val, ";"); j > -1 {
				val = val[:j]
			}
			return url.QueryEscape(strings.Trim(val, "\"' "))
		}
		if i := strings.Index(cd, "filename="); i > -1 {
			val := cd[i+9:]
			if j := strings.IndexAny(val, ";"); j > -1 {
				val = val[:j]
			}
			return strings.Trim(val, "\"' ")
		}
	}
	u, err := url.Parse(resp.Request.URL.String())
	if err == nil {
		if b := filepath.Base(u.Path); b != "." && b != "/" {
			return b
		}
	}
	return "download.zip"
}

func downloadFile(h *httpClient, downloadPageURL, format, dir string) (*downloadResult, error) {
	doc, err := h.getDoc(downloadPageURL)
	if err != nil {
		return nil, err
	}
	blob, ok := doc.Find("div#pagedata").Attr("data-blob")
	if !ok {
		return nil, fmt.Errorf("no data-blob")
	}
	var bd map[string]interface{}
	json.Unmarshal([]byte(blob), &bd)

	items, _ := bd["digital_items"].([]interface{})
	if len(items) == 0 {
		return nil, fmt.Errorf("no digital items")
	}
	item, _ := items[0].(map[string]interface{})
	downloads, _ := item["downloads"].(map[string]interface{})
	dlData, _ := downloads[formats[format]].(map[string]interface{})
	dlURL, _ := dlData["url"].(string)

	itemType, _ := item["type"].(string)
	itemID := int(item["item_id"].(float64))

	fileName, err := doDownload(h, dlURL, dir)
	if err != nil {
		statURL := strings.Replace(dlURL, "/download/", "/statdownload/", 1)
		resp, err2 := h.get(statURL)
		if err2 != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		m := retryURLRegex.FindSubmatch(body)
		if m == nil {
			return nil, fmt.Errorf("download expired, no retry URL")
		}
		fileName, err = doDownload(h, string(m[1]), dir)
		if err != nil {
			return nil, err
		}
	}
	return &downloadResult{fileName: fileName, itemType: itemType, itemID: itemID}, nil
}

func downloadAlbum(h *httpClient, doc *goquery.Document, format, dir, emailAddr, country, zipcode string) *albumInfo {
	ai, err := getAlbumInfo(doc)
	if err != nil {
		out("error: %v\n", err)
		return &albumInfo{}
	}
	td := ai.tralbumData
	hd := ai.headData

	hasAudio, _ := td["hasAudio"].(bool)
	if !hasAudio {
		out("  no audio available\n")
		return ai
	}

	freePage, _ := td["freeDownloadPage"].(string)
	headID, _ := hd["@id"].(string)

	inAlbum, _ := hd["inAlbum"].(map[string]interface{})
	if inAlbum == nil {
		inAlbum = hd
	}
	relList, _ := inAlbum["albumRelease"].([]interface{})

	var albumRelease map[string]interface{}
	for _, r := range relList {
		if obj, ok := r.(map[string]interface{}); ok {
			if id, _ := obj["@id"].(string); id == headID {
				albumRelease = obj
				break
			}
		}
	}

	trURL, _ := td["url"].(string)
	current, _ := td["current"].(map[string]interface{})
	currentType, _ := current["type"].(string)
	currentID := current["id"]

	if freePage != "" {
		dr, err := downloadFile(h, freePage, format, dir)
		if err != nil {
			out("  error: %v\n", err)
			return ai
		}
		ai.isDownloaded = true
		ai.fileName = dr.fileName
	} else if albumRelease != nil {
		offers, _ := albumRelease["offers"].(map[string]interface{})
		if offers != nil {
			price, _ := offers["price"].(float64)
			if price == 0.0 && emailAddr != "" {
				formData := url.Values{
					"encoding_name": {"none"},
					"item_id":       {fmt.Sprintf("%v", currentID)},
					"item_type":     {currentType},
					"address":       {emailAddr},
					"country":       {country},
					"postcode":      {zipcode},
				}
				resp, err := h.postForm(trURL+"/email_download", formData)
				if err != nil {
					out("  email error: %v\n", err)
					return ai
				}
				defer resp.Body.Close()
				var result map[string]interface{}
				json.NewDecoder(resp.Body).Decode(&result)
				if ok, _ := result["ok"].(bool); !ok {
					out("  email rejected by server\n")
					return ai
				}
				out("  check your inbox for the download link\n")
				return ai
			}
		}
	}

	if isPurchased, _ := td["is_purchased"].(bool); isPurchased {
		ciStr, ok := doc.Find("script[data-tralbum-collect-info]").Attr("data-tralbum-collect-info")
		if ok {
			var ci map[string]interface{}
			json.Unmarshal([]byte(ciStr), &ci)
			fanID := int(ci["fan_id"].(float64))

			searchBody, _ := json.Marshal(map[string]interface{}{
				"fan_id":      fanID,
				"search_key":  td["current"].(map[string]interface{})["title"],
				"search_type": "collection",
			})
			resp, err := h.postJSON("https://bandcamp.com/api/fancollection/1/search_items", searchBody)
			if err != nil {
				out("  collection search failed: %v\n", err)
				return ai
			}
			defer resp.Body.Close()
			var results map[string]interface{}
			json.NewDecoder(resp.Body).Decode(&results)

			tralbums, _ := results["tralbums"].([]interface{})
			redownloadURLs, _ := results["redownload_urls"].(map[string]interface{})
			itemType, _ := td["item_type"].(string)
			wantedID := fmt.Sprintf("%s:%v", itemType[:1], td["id"])

			for _, t := range tralbums {
				ta, _ := t.(map[string]interface{})
				foundID := fmt.Sprintf("%s:%v", ta["tralbum_type"], ta["tralbum_id"])
				if foundID == wantedID {
					saleKey := fmt.Sprintf("%s%v", ta["sale_item_type"], ta["sale_item_id"])
					if dlURL, ok := redownloadURLs[saleKey].(string); ok {
						dr, err := downloadFile(h, dlURL, format, dir)
						if err != nil {
							out("  error: %v\n", err)
							return ai
						}
						ai.isDownloaded = true
						ai.fileName = dr.fileName
					}
					break
				}
			}
		}
	}

	if !ai.isDownloaded {
		out("  not free (use --cookies or --identity for purchased albums)\n")
	}
	return ai
}

func unzipAlbum(fpath string) []string {
	dirName := fpath[:len(fpath)-4]
	r, err := zip.OpenReader(fpath)
	if err != nil {
		out("  unzip error: %v\n", err)
		return nil
	}
	defer r.Close()
	os.MkdirAll(dirName, 0o755)

	var files []string
	for _, f := range r.File {
		fp := filepath.Join(dirName, f.Name)
		files = append(files, fp)
		if f.FileInfo().IsDir() {
			os.MkdirAll(fp, 0o755)
			continue
		}
		outFile, err := os.Create(fp)
		if err != nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			outFile.Close()
			continue
		}
		io.Copy(outFile, rc)
		rc.Close()
		outFile.Close()
	}
	os.Remove(fpath)
	return files
}

func postDownload(ai *albumInfo, noUnzip bool) {
	if ai.fileName == "" {
		return
	}
	if !noUnzip && strings.HasSuffix(ai.fileName, ".zip") {
		unzipAlbum(ai.fileName)
	}
	out("  saved to %s\n", ai.fileName)
}

func main() {
	var dir, format, emailAddr, country, zipcode, cookies, identity string
	var force, noUnzip, debug bool
	var jobs int

	rootCmd := &cobra.Command{
		Use:          "banded [flags] URL...",
		Version:      "1.0.0",
		Short:        "a bandcamp downloader for free stuff",
		Args:         cobra.MinimumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if _, ok := formats[format]; !ok {
				return fmt.Errorf("invalid format %q", format)
			}

			h := newHTTPClient(cookies, identity)
			var mu sync.Mutex
			downloaded := make(map[string]bool)
			sem := make(chan struct{}, jobs)
			var wg sync.WaitGroup
			var count atomic.Int32

			dl := func(rawURL string) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				doc, err := h.getDoc(rawURL)
				if err != nil {
					out("error: %s: %v\n", rawURL, err)
					return
				}

				ogType := doc.Find("head meta[property='og:type']").AttrOr("content", "")

				switch ogType {
				case "album", "song":
					ai, err := getAlbumInfo(doc)
					if err != nil {
						out("error: %v\n", err)
						return
					}
					td := ai.tralbumData
					current, _ := td["current"].(map[string]interface{})
					ct, _ := current["type"].(string)
					cid := current["id"]
					k := fmt.Sprintf("%s:%v", ct[:1], cid)

					mu.Lock()
					if !force && downloaded[k] {
						mu.Unlock()
						if debug {
							out("  skipping %s (already downloaded)\n", rawURL)
						}
						return
					}
					downloaded[k] = true
					mu.Unlock()

					out("%s\n", albumTitle(td))
					ret := downloadAlbum(h, doc, format, dir, emailAddr, country, zipcode)
					if ret.isDownloaded {
						postDownload(ret, noUnzip)
						count.Add(1)
					}

				case "band":
					bandName, releases, err := getLabelInfo(doc)
					if err != nil {
						out("error: %v\n", err)
						return
					}
					out("%s \u2014 %d releases\n\n", bandName, len(releases))
					for _, rel := range releases {
						k := fmt.Sprintf("%s:%d", rel.typ[:1], rel.id)
						mu.Lock()
						if !force && downloaded[k] {
							mu.Unlock()
							if debug {
								out("  skipping %s (already downloaded)\n", rel.url)
							}
							continue
						}
						downloaded[k] = true
						mu.Unlock()

						rdoc, err := h.getDoc(rel.url)
						if err != nil {
							out("error: %s: %v\n", rel.url, err)
							continue
						}
						rai, err := getAlbumInfo(rdoc)
						if err != nil {
							out("error: %v\n", err)
							continue
						}
						out("%s\n", albumTitle(rai.tralbumData))
						ret := downloadAlbum(h, rdoc, format, dir, emailAddr, country, zipcode)
						if ret.isDownloaded {
							postDownload(ret, noUnzip)
							count.Add(1)
						}
						out("\n")
					}

				default:
					out("error: unsupported page type %q for %s\n", ogType, rawURL)
				}
			}

			for _, rawURL := range args {
				wg.Add(1)
				go dl(rawURL)
			}
			wg.Wait()
			n := count.Load()
			if n == 1 {
				out("done. 1 album downloaded.\n")
			} else {
				out("done. %d albums downloaded.\n", n)
			}
			return nil
		},
	}

	flags := rootCmd.Flags()
	flags.StringVarP(&dir, "dir", "d", ".", "download directory")
	flags.StringVarP(&format, "format", "f", "FLAC", "format (FLAC, V0MP3, 320MP3, AAC, Ogg, ALAC, WAV, AIFF)")
	flags.StringVarP(&emailAddr, "email", "e", "", "email for $0 downloads")
	flags.StringVarP(&country, "country", "c", "United States", "country")
	flags.StringVarP(&zipcode, "zipcode", "z", "00000", "zipcode")
	flags.StringVar(&cookies, "cookies", "", "path to cookies.txt")
	flags.StringVar(&identity, "identity", "", "identity cookie value")
	flags.BoolVar(&force, "force", false, "re-download already downloaded albums")
	flags.BoolVar(&noUnzip, "no-unzip", false, "don't unzip downloaded albums")
	flags.BoolVar(&debug, "debug", false, "verbose logging")
	flags.IntVarP(&jobs, "jobs", "j", 4, "concurrent downloads")

	if err := rootCmd.Execute(); err != nil {
		os.Exit(1)
	}
}
