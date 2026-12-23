package goodls

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/PuerkitoBio/goquery"
	cli "github.com/urfave/cli/v2"
	"github.com/vbauerster/mpb/v8"
	"github.com/vbauerster/mpb/v8/decor"
	"golang.org/x/sync/errgroup"
	"golang.org/x/term"
)

const (
	appname = "goodls"
	envval  = "GOODLS_APIKEY"
	anyurl  = "https://drive.google.com/uc?export=download"
	docutl  = "https://docs.google.com/"
)

// Para : Structure for each parameter
type Para struct {
	APIKey                string
	Client                *http.Client
	ContentType           string
	Disp                  bool
	DlFolder              bool
	DownloadBytes         int64
	Ext                   string
	Filename              string
	ID                    string
	InputtedMimeType      []string
	Kind                  string
	Notcreatetopdirectory bool
	OverWrite             bool
	ResourceKey           string
	Resumabledownload     string
	SearchID              string
	ShowFileInf           bool
	Size                  int64
	Skip                  bool
	SkipError             bool
	URL                   string
	WorkDir               string
	URLForLargeFile       string
	Concurrency           int
	Zip                   bool

	ConflictStrategy string
	ConflictResolved bool
	MCPMode          bool // True when operating inside an MCP server

	Proxy      string
	Verbose    bool
	Retry      int
	RetryDelay int
	JSONOutput bool

	Progress    *mpb.Progress
	ResultJSONs *[]string
	mu          *sync.Mutex
}

// Clone : Deep copy necessary fields to prevent race conditions during concurrent execution.
func (p *Para) Clone() *Para {
	newP := *p
	return &newP
}

// getHTTPClient : Returns a new HTTP client configured with proxy settings and cookie jar.
func (p *Para) getHTTPClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	transport := &http.Transport{
		Proxy: http.ProxyFromEnvironment,
	}
	if p.Proxy != "" {
		if proxyURL, err := url.Parse(p.Proxy); err == nil {
			transport.Proxy = http.ProxyURL(proxyURL)
		} else {
			if p.Verbose {
				p.mu.Lock()
				fmt.Fprintf(os.Stderr, "[Verbose] Invalid proxy URL %s: %v\n", p.Proxy, err)
				p.mu.Unlock()
			}
		}
	}
	return &http.Client{
		Jar:       jar,
		Transport: transport,
	}
}

// resolveConflict handles file existing conflicts
func (p *Para) resolveConflict(targetPath string, remoteTime time.Time) (string, string, error) {
	if !chkFile(targetPath) {
		return targetPath, "overwrite", nil
	}

	strategy := p.ConflictStrategy

	if strategy == "prompt" && p.MCPMode {
		return "", "", fmt.Errorf("File '%s' already exists. Ask the user for the preferred conflict resolution strategy (skip, overwrite, newer, rename) and call this tool again with the explicit 'conflict' parameter.", filepath.Base(targetPath))
	}

	// Graceful fallback for non-interactive environments outside MCP
	if strategy == "prompt" && !term.IsTerminal(int(syscall.Stdin)) {
		strategy = "rename"
	}

prompt_loop:
	for {
		switch strategy {
		case "skip":
			return targetPath, "skip", nil
		case "overwrite":
			return targetPath, "overwrite", nil
		case "newer":
			localInfo, err := os.Stat(targetPath)
			if err != nil {
				return targetPath, "overwrite", nil
			}
			if remoteTime.IsZero() {
				if !p.Disp {
					p.mu.Lock()
					fmt.Fprintf(os.Stderr, "[*] Warning: Cannot determine remote time for '%s'. Falling back to 'rename'.\n", filepath.Base(targetPath))
					p.mu.Unlock()
				}
				strategy = "rename"
				continue prompt_loop
			}
			if remoteTime.After(localInfo.ModTime()) {
				return targetPath, "overwrite", nil
			}
			return targetPath, "skip", nil
		case "rename":
			ext := filepath.Ext(targetPath)
			base := targetPath[:len(targetPath)-len(ext)]

			timestamp := time.Now().Format("20060102_150405")
			newPath := fmt.Sprintf("%s_%s%s", base, timestamp, ext)
			if !chkFile(newPath) {
				return newPath, "overwrite", nil
			}

			for i := 1; ; i++ {
				newPath = fmt.Sprintf("%s_%s_%d%s", base, timestamp, i, ext)
				if !chkFile(newPath) {
					return newPath, "overwrite", nil
				}
			}
		case "prompt":
			p.mu.Lock()
			fmt.Fprintf(os.Stderr, "\r\033[K[Conflict] File '%s' already exists.\n", filepath.Base(targetPath))
			if p.DlFolder {
				fmt.Fprintf(os.Stderr, "Hint: You are downloading a folder. Use '--conflict [skip|overwrite|newer|rename]' to avoid repeated prompts.\n")
			}
			fmt.Fprintf(os.Stderr, "Choose action - [s]kip, [o]verwrite, [n]ewer, [r]ename, [a]bort: ")

			var input string
			var b [1]byte
			// Raw read to explicitly prevent bufio from consuming the pipe stream ahead of time
			for {
				n, err := os.Stdin.Read(b[:])
				if err != nil || n == 0 {
					break
				}
				if b[0] == '\n' {
					break
				}
				if b[0] != '\r' {
					input += string(b[0])
				}
			}
			p.mu.Unlock()

			input = strings.TrimSpace(strings.ToLower(input))
			switch input {
			case "s", "skip":
				return targetPath, "skip", nil
			case "o", "overwrite":
				return targetPath, "overwrite", nil
			case "n", "newer":
				strategy = "newer"
			case "r", "rename":
				strategy = "rename"
			case "a", "abort":
				return targetPath, "abort", fmt.Errorf("download aborted by user for %s", targetPath)
			default:
				p.mu.Lock()
				fmt.Fprintf(os.Stderr, "Invalid input. Please try again.\n")
				p.mu.Unlock()
			}
		default:
			return targetPath, "skip", fmt.Errorf("unknown conflict strategy: %s", strategy)
		}
	}
}

// getURLFromHTML : Get the download URL from HTML robustly.
func (p *Para) getURLFromHTML(html *http.Response) error {
	br := html.Body
	doc, err := goquery.NewDocumentFromReader(br)
	if err != nil {
		return err
	}

	var urlStr string
	var b bool
	var form *goquery.Selection

	// Strategy 1: Conventional id="download-form"
	form = doc.Find("form[id='download-form']")
	if form.Length() > 0 {
		urlStr, b = form.Attr("action")
	}

	// Strategy 2: Any <form> tag with action containing "confirm="
	if !b {
		doc.Find("form").Each(func(i int, s *goquery.Selection) {
			if act, exists := s.Attr("action"); exists && strings.Contains(act, "confirm=") {
				urlStr = act
				b = true
				form = s
			}
		})
	}

	// Strategy 3: Specific <a> tag link
	if !b {
		link := doc.Find("a[id='uc-download-link']")
		if link.Length() > 0 {
			if href, exists := link.Attr("href"); exists {
				urlStr = href
				b = true
			}
		}
	}

	// Strategy 4: Raw HTML regex fallback
	if !b {
		rawHTML, _ := doc.Html()
		re := regexp.MustCompile(`/uc\?export=download(?:&amp;|&)confirm=[A-Za-z0-9_]+`)
		match := re.FindString(rawHTML)
		if match != "" {
			urlStr = strings.ReplaceAll(match, "&amp;", "&")
			b = true
			if !strings.HasPrefix(urlStr, "http") {
				urlStr = "https://drive.google.com" + urlStr
			}
		}
	}

	if !b {
		if p.Verbose {
			p.mu.Lock()
			rawHTML, _ := doc.Html()
			fmt.Fprintf(os.Stderr, "[Verbose] Failed to parse HTML. Raw HTML snippet length: %d\n", len(rawHTML))
			p.mu.Unlock()
		}
		return fmt.Errorf("failed to extract Google Drive large-file warning download URL (specification of the endpoint might have been changed)")
	}

	if p.Verbose {
		p.mu.Lock()
		fmt.Fprintf(os.Stderr, "[Verbose] Extracted confirmation URL: %s\n", urlStr)
		p.mu.Unlock()
	}

	req, err := http.NewRequest("GET", urlStr, nil)
	if err != nil {
		return err
	}
	q := req.URL.Query()
	if form != nil && form.Length() > 0 {
		form.Find("input").Each(func(i int, s *goquery.Selection) {
			t, bAttr := s.Attr("type")
			if t == "hidden" && bAttr {
				name, _ := s.Attr("name")
				value, _ := s.Attr("value")
				q.Add(name, value)
			}
		})
	}
	if p.ResourceKey != "" && q.Get("resourcekey") == "" {
		q.Set("resourcekey", p.ResourceKey)
	}
	req.URL.RawQuery = q.Encode()
	p.URLForLargeFile = req.URL.String()
	return nil
}

// saveFile : Save retrieved data as a file with progress bar integration.
func (p *Para) saveFile(res *http.Response) error {
	defer res.Body.Close()

	var err error
	if len(res.Header["Content-Type"]) > 0 {
		p.ContentType = res.Header["Content-Type"][0]
	}
	if err = p.getFilename(res); err != nil {
		return err
	}

	targetPath := filepath.Join(p.WorkDir, p.Filename)

	if p.DownloadBytes == -1 && !p.ConflictResolved {
		var remoteTime time.Time
		if lastModified := res.Header.Get("Last-Modified"); lastModified != "" {
			if t, err := http.ParseTime(lastModified); err == nil {
				remoteTime = t
			}
		}

		resolvedPath, action, err := p.resolveConflict(targetPath, remoteTime)
		if err != nil {
			return err
		}
		if action == "skip" {
			p.Filename = filepath.Base(targetPath)
			if !p.Disp {
				p.mu.Lock()
				fmt.Fprintf(os.Stderr, "[*] Skipped: '%s' already exists.\n", p.Filename)
				p.mu.Unlock()
			}
			return nil
		}

		p.Filename = filepath.Base(resolvedPath)
		targetPath = resolvedPath
		p.ConflictResolved = true
	}

	var file *os.File
	if p.DownloadBytes == -1 {
		file, err = os.Create(targetPath)
	} else {
		file, err = os.OpenFile(targetPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0666)
	}
	if err != nil {
		return err
	}
	defer file.Close()

	var reader io.Reader = res.Body

	if p.Size <= 0 {
		p.Size = res.ContentLength
	}

	var bar *mpb.Bar
	if !p.Disp && p.Progress != nil && !p.MCPMode {
		nameDecor := decor.Name(p.Filename, decor.WCSyncSpaceR)
		if p.Size > 0 {
			bar = p.Progress.AddBar(p.Size,
				mpb.PrependDecorators(
					nameDecor,
					decor.CountersKibiByte("% .2f / % .2f", decor.WCSyncSpaceR),
				),
				mpb.AppendDecorators(
					decor.EwmaETA(decor.ET_STYLE_GO, 90),
					decor.Name(" ] "),
					decor.Percentage(),
				),
			)
		} else {
			bar = p.Progress.AddBar(0,
				mpb.PrependDecorators(
					nameDecor,
					decor.CurrentKibiByte("% .2f", decor.WCSyncSpaceR),
				),
				mpb.AppendDecorators(
					decor.OnComplete(decor.Spinner(nil), "Done"),
				),
			)
		}
		proxy := bar.ProxyReader(res.Body)
		reader = proxy
	}

	_, err = io.Copy(file, reader)

	if bar != nil {
		if err != nil {
			bar.Abort(false)
		} else {
			bar.SetTotal(-1, true)
		}
	}

	if err != nil {
		return err
	}

	fileInfo, err := file.Stat()
	if err != nil {
		return err
	}

	resJSON := fmt.Sprintf("{\"Filename\": %s, \"Type\": %s, \"MimeType\": %s, \"FileSize\": %d}", jsonString(p.Filename), jsonString(p.Kind), jsonString(p.ContentType), fileInfo.Size())
	p.mu.Lock()
	*p.ResultJSONs = append(*p.ResultJSONs, resJSON)
	if p.Disp && !p.MCPMode && !p.JSONOutput {
		fmt.Println(resJSON)
	}
	p.mu.Unlock()

	return nil
}

// jsonString : Quote s as a JSON string literal (without HTML escaping).
func jsonString(s string) string {
	var sb strings.Builder
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(s); err != nil {
		return `""`
	}
	return strings.TrimSuffix(sb.String(), "\n")
}

// getFilename : Retrieve filename from header.
func (p *Para) getFilename(s *http.Response) error {
	if len(s.Header["Content-Disposition"]) > 0 {
		_, paraMap, err := mime.ParseMediaType(s.Header["Content-Disposition"][0])
		if err != nil {
			return err
		}
		if p.Filename == "" {
			p.Filename = paraMap["filename"]
		}
	} else {
		body, _ := io.ReadAll(s.Body)
		rFilename := regexp.MustCompile(`<span class="uc-name-size"><a[\w\s\S]+?>([\w\s\S]+?)<\/a>`)
		matches := rFilename.FindAllStringSubmatch(string(body), -1)
		if len(matches) == 0 {
			return fmt.Errorf("file ID [ %s ] cannot be downloaded", p.ID)
		}
		p.Filename = matches[0][1]
	}
	return nil
}

// downloadLargeFile : When a large size of file is downloaded, this method is used.
func (p *Para) downloadLargeFile() error {
	if p.APIKey != "" {
		dlfile, err := p.getFileInfFromP()
		if err != nil {
			return err
		}
		p.Size = dlfile.Size
	}
	res, err := p.fetch(p.URLForLargeFile)
	if err != nil {
		return err
	}
	if res.StatusCode != 200 && p.Kind != "file" {
		return fmt.Errorf("error: This error occurs when it downloads a large file of Google Docs.\nMessage: %+v", res)
	}
	return p.saveFile(res)
}

// fetch : Fetch data from Google Drive with automatic exponential backoff retry support.
func (p *Para) fetch(reqURL string) (*http.Response, error) {
	rkID := ""
	rk := ""
	if p.APIKey != "" && p.ResourceKey != "" {
		rkID = p.ID
		rk = p.ResourceKey
	}
	return p.fetchWithResourceKey(reqURL, rkID, rk)
}

// fetchWithResourceKey : Fetch data from Google Drive with optional X-Goog-Drive-Resource-Keys header and retry support.
func (p *Para) fetchWithResourceKey(reqURL, rkID, rk string) (*http.Response, error) {
	var res *http.Response
	var err error

	maxRetries := p.Retry
	if maxRetries < 0 {
		maxRetries = 0
	}

	for i := 0; i <= maxRetries; i++ {
		req, reqErr := http.NewRequest("GET", reqURL, nil)
		if reqErr != nil {
			return nil, reqErr
		}
		setResourceKeyHeader(req, rkID, rk)

		if p.Verbose {
			p.mu.Lock()
			fmt.Fprintf(os.Stderr, "[Verbose] Fetching URL: %s (Attempt %d/%d)\n", reqURL, i+1, maxRetries+1)
			p.mu.Unlock()
		}

		res, err = p.Client.Do(req)

		if err == nil {
			if res.StatusCode == 429 || res.StatusCode >= 500 {
				if p.Verbose {
					p.mu.Lock()
					fmt.Fprintf(os.Stderr, "[Verbose] HTTP %d received for %s\n", res.StatusCode, reqURL)
					p.mu.Unlock()
				}
				res.Body.Close()
				err = fmt.Errorf("HTTP %d", res.StatusCode)
			} else {
				if p.Verbose {
					p.mu.Lock()
					fmt.Fprintf(os.Stderr, "[Verbose] Success HTTP %d for %s\n", res.StatusCode, reqURL)
					p.mu.Unlock()
				}
				return res, nil
			}
		} else {
			if p.Verbose {
				p.mu.Lock()
				fmt.Fprintf(os.Stderr, "[Verbose] Error fetching %s: %v\n", reqURL, err)
				p.mu.Unlock()
			}
		}

		if i < maxRetries {
			delay := time.Duration(p.RetryDelay) * time.Second * time.Duration(1<<i)
			if p.Verbose {
				p.mu.Lock()
				fmt.Fprintf(os.Stderr, "[Verbose] Waiting %v before retry...\n", delay)
				p.mu.Unlock()
			}
			time.Sleep(delay)
		}
	}
	return nil, err
}

func (p *Para) buildAnonymousDownloadURL() string {
	u := anyurl + "&id=" + url.QueryEscape(p.ID)
	if p.ResourceKey != "" {
		u += "&resourcekey=" + url.QueryEscape(p.ResourceKey)
	}
	return u
}

// checkURL : Parse inputted URL.
func (p *Para) checkURL(s string) error {
	var err error
	p.ResourceKey = ""
	if parsedURL, parseErr := url.Parse(s); parseErr == nil {
		q := parsedURL.Query()
		if rk := q.Get("resourcekey"); rk != "" {
			p.ResourceKey = rk
		} else if rk := q.Get("resourceKey"); rk != "" {
			p.ResourceKey = rk
		}
	}

	r := regexp.MustCompile(`google\.com\/(\w.+)\/d\/(\w.+)\/`)
	r2 := regexp.MustCompile(`drive.google.com\/uc\?(export\=\w+|id\=([\w\S]+))&(export\=\w+|id\=([\w\S]+))`)
	openRegex := regexp.MustCompile(`drive\.google\.com\/open\?`)
	colabRegex := regexp.MustCompile(`colab\.research\.google\.com\/drive\/([a-zA-Z0-9-_]+)`)

	if colabRegex.MatchString(s) {
		res := colabRegex.FindStringSubmatch(s)
		p.Kind = "file"
		p.ID = res[1]
		p.URL = p.buildAnonymousDownloadURL()

		if p.APIKey != "" && p.ShowFileInf {
			if err := p.showFileInf(); err != nil {
				return err
			}
			return nil
		}
		return nil
	} else if r.MatchString(s) {
		res := r.FindAllStringSubmatch(s, -1)
		p.Kind = res[0][1]
		p.ID = res[0][2]
		if p.Kind == "file" {
			p.URL = p.buildAnonymousDownloadURL()
		} else {
			if p.Ext == "" {
				p.Ext = "pdf"
			} else if p.Ext == "ms" {
				switch p.Kind {
				case "spreadsheets":
					p.Ext = "xlsx"
				case "document":
					p.Ext = "docx"
				case "presentation":
					p.Ext = "pptx"
				}
			}
			if p.Kind == "presentation" {
				p.URL = docutl + p.Kind + "/d/" + p.ID + "/export/" + p.Ext
				if p.ResourceKey != "" {
					p.URL += "?resourcekey=" + url.QueryEscape(p.ResourceKey)
				}
			} else {
				p.URL = docutl + p.Kind + "/d/" + p.ID + "/export?format=" + p.Ext
				if p.ResourceKey != "" {
					p.URL += "&resourcekey=" + url.QueryEscape(p.ResourceKey)
				}
			}
		}

		if p.APIKey != "" && p.Kind == "file" {
			p.URL = strings.TrimRight(driveAPIBaseURL, "/") + "/files/" + p.ID + "?alt=media&supportsAllDrives=true&key=" + p.APIKey
			dlfile, err := p.getFileInfFromP()
			if err != nil {
				return err
			}
			if p.ResourceKey == "" && dlfile.ResourceKey != "" {
				p.ResourceKey = dlfile.ResourceKey
			}
			p.Filename = dlfile.Name
			p.Size = dlfile.Size
		}

		if p.APIKey != "" && p.ShowFileInf {
			if err := p.showFileInf(); err != nil {
				return err
			}
			return nil
		}
	} else if r2.MatchString(s) {
		u, err := url.Parse(s)
		if err != nil {
			return err
		}
		q := u.Query()
		p.Kind = "file"
		p.ID = q["id"][0]
		p.URL = p.buildAnonymousDownloadURL()
		if p.APIKey != "" && p.ShowFileInf {
			if err := p.showFileInf(); err != nil {
				return err
			}
			return nil
		}
	} else if openRegex.MatchString(s) {
		u, err := url.Parse(s)
		if err != nil {
			return err
		}
		id := u.Query().Get("id")
		if id == "" {
			return errors.New("URL is wrong")
		}
		p.Kind = "file"
		p.ID = id
		p.URL = p.buildAnonymousDownloadURL()
		if p.APIKey != "" && p.ShowFileInf {
			if err := p.showFileInf(); err != nil {
				return err
			}
			return nil
		}
	} else {
		folder := regexp.MustCompile(`google\.com\/drive\/(?:u\/\d+\/)?folders\/([a-zA-Z0-9-_]+)`)
		if folder.MatchString(s) {
			p.DlFolder = true
			res := folder.FindAllStringSubmatch(s, -1)
			p.SearchID = res[0][1]
			if p.APIKey != "" {
				err = p.getFilesFromFolder()
				if err != nil {
					return err
				}
			} else {
				return errors.New("please use API key to download files in a folder")
			}
		} else {
			return errors.New("URL is wrong")
		}
	}
	return nil
}

// download : Main method of download.
func (p *Para) download(url string) error {
	var err error
	err = p.checkURL(url)
	if err != nil {
		return err
	}
	if p.APIKey != "" && p.ShowFileInf {
		return nil
	} else if p.APIKey == "" && p.ShowFileInf {
		return errors.New("when you want to use the option '--fileinf', please use API key")
	} else if p.APIKey != "" && p.DlFolder {
		return nil
	}

	p.Client = p.getHTTPClient()

	res, err := p.fetch(p.URL)
	if err != nil {
		return err
	}
	if res.StatusCode == 200 {
		_, chk := res.Header["Content-Disposition"]
		if chk {
			return p.saveFile(res)
		}
		if err := p.getURLFromHTML(res); err != nil {
			return err
		}
		if len(p.URLForLargeFile) == 0 && p.Kind == "file" {
			return fmt.Errorf("file ID [ %s ] is not shared, while the file is existing", p.ID)
		} else if len(p.URLForLargeFile) == 0 && p.Kind != "file" {
			return p.saveFile(res)
		} else {
			if p.APIKey != "" && p.Resumabledownload != "" {
				p.DownloadBytes, err = getDownloadBytes(p.Resumabledownload)
				if err != nil {
					return err
				}
				return p.resumableDownload()
			}
			return p.downloadLargeFile()
		}
	}
	return fmt.Errorf("file ID [ %s ] cannot be downloaded as [ %s ]", p.ID, p.Ext)
}

// handler : Initialize of "Para".
func handler(c *cli.Context) error {
	var err error
	workdir := c.String("directory")
	if workdir == "" {
		workdir, err = filepath.Abs(".")
		if err != nil {
			return err
		}
	}

	concurrency := c.Int("concurrency")
	if concurrency <= 0 {
		concurrency = 5
	}

	conflict := strings.ToLower(c.String("conflict"))
	if c.Bool("overwrite") {
		conflict = "overwrite"
	} else if c.Bool("skip") {
		conflict = "skip"
	}

	switch conflict {
	case "prompt", "skip", "overwrite", "newer", "rename":
		// valid
	default:
		return fmt.Errorf("invalid conflict strategy: %s", conflict)
	}

	disp := c.Bool("NoProgress")
	if c.Bool("json") {
		disp = true
	}

	p := &Para{
		Disp:              disp,
		DownloadBytes:     -1,
		Ext:               c.String("extension"),
		OverWrite:         c.Bool("overwrite"),
		Resumabledownload: c.String("resumabledownload"),
		ShowFileInf:       c.Bool("fileinf"),
		Skip:              c.Bool("skip"),
		SkipError:         c.Bool("skiperror"),
		WorkDir:           workdir,
		DlFolder:          false,
		Concurrency:       concurrency,
		ConflictStrategy:  conflict,
		InputtedMimeType: func(mime string) []string {
			if mime != "" {
				return regexp.MustCompile(`\s*,\s*`).Split(mime, -1)
			}
			return nil
		}(c.String("mimetype")),
		Notcreatetopdirectory: c.Bool("notcreatetopdirectory"),
		Zip:                   c.Bool("zip"),
		Proxy:                 c.String("proxy"),
		Verbose:               c.Bool("verbose"),
		Retry:                 c.Int("retry"),
		RetryDelay:            c.Int("retry-delay"),
		JSONOutput:            c.Bool("json"),
		ResultJSONs:           &[]string{},
		mu:                    &sync.Mutex{},
	}

	ignoreAPIKey := c.Bool("no-apikey")
	rawKey := c.String("apikey")
	envv := os.Getenv(envval)
	var apiKeySource string

	if ignoreAPIKey {
		p.APIKey = ""
		fmt.Fprintf(os.Stderr, "[*] API Key Explicitly Ignored via --no-apikey flag. Running in anonymous access mode.\n")
	} else {
		if rawKey != "" {
			p.APIKey = strings.TrimSpace(rawKey)
			apiKeySource = "CLI Flag (--apikey / --key)"
		} else if envv != "" && strings.TrimSpace(envv) != "" {
			p.APIKey = strings.TrimSpace(envv)
			apiKeySource = fmt.Sprintf("Environment Variable (%s)", envval)
		}

		if p.APIKey != "" {
			maskedKey := p.APIKey
			if len(maskedKey) > 8 {
				maskedKey = maskedKey[:4] + strings.Repeat("*", len(maskedKey)-8) + maskedKey[len(maskedKey)-4:]
			} else {
				maskedKey = strings.Repeat("*", len(maskedKey))
			}
			fmt.Fprintf(os.Stderr, "[*] API Key Detected\n")
			fmt.Fprintf(os.Stderr, "    - Source: %s\n", apiKeySource)
			fmt.Fprintf(os.Stderr, "    - Key   : %s\n", maskedKey)
		} else {
			fmt.Fprintf(os.Stderr, "[*] No API Key provided. Running in anonymous access mode.\n")
		}
	}

	if !p.Disp {
		p.Progress = mpb.New(mpb.WithWidth(60))
	}

	urlFlag := c.String("url")
	if urlFlag != "" {
		p.Filename = c.String("filename")
		err = p.download(urlFlag)
		if err != nil {
			return err
		}
	} else if term.IsTerminal(int(syscall.Stdin)) {
		cli.ShowAppHelp(c)
		return nil
	} else {
		var urls []string
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			text := scanner.Text()
			if text == "end" {
				break
			}
			urls = append(urls, text)
		}
		if scanner.Err() != nil {
			return scanner.Err()
		}
		if len(urls) == 0 {
			return fmt.Errorf("no URL data. Please check help\n\n $ %s --help", appname)
		}

		sem := make(chan struct{}, p.Concurrency)
		eg, _ := errgroup.WithContext(context.Background())
		for _, u := range urls {
			u := u
			eg.Go(func() error {
				sem <- struct{}{}
				defer func() { <-sem }()

				workerP := p.Clone()
				workerP.Filename = ""
				err := workerP.download(u)
				if err != nil {
					fmt.Fprintf(os.Stderr, "## Skipped: Error: %v\n", err)
				}
				return nil
			})
		}
		eg.Wait()
	}

	if p.Progress != nil {
		p.Progress.Wait()
	}

	if p.JSONOutput && !p.MCPMode {
		fmt.Printf("[%s]\n", strings.Join(*p.ResultJSONs, ","))
	} else if !p.Disp && !p.MCPMode {
		for _, jsonRes := range *p.ResultJSONs {
			fmt.Println(jsonRes)
		}
	}

	return nil
}

// createHelp : Create help document using cli v2.
func createHelp() *cli.App {
	// Override the default version flag alias to free up '-v' for verbose logging.
	cli.VersionFlag = &cli.BoolFlag{
		Name:    "version",
		Aliases: []string{"V"},
		Usage:   "print the version",
	}

	app := &cli.App{
		Name:    appname,
		Authors: []*cli.Author{{Name: "tanaike [ https://github.com/tanaikech/" + appname + " ] ", Email: "tanaike@hotmail.com"}},
		Usage:   "Download shared files on Google Drive.",
		Version: "3.5.0",
		Commands: []*cli.Command{
			{
				Name:  "mcp",
				Usage: "Run the tool as an MCP (Model Context Protocol) server over stdio",
				Action: func(c *cli.Context) error {
					return RunMCP()
				},
			},
		},
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:    "url",
				Aliases: []string{"u"},
				Usage:   "URL of shared file on Google Drive. This is a required parameter.",
			},
			&cli.StringFlag{
				Name:    "extension",
				Aliases: []string{"e"},
				Usage:   "Extension of output file. This is for only Google Docs (Spreadsheet, Document, Presentation).",
				Value:   "pdf",
			},
			&cli.StringFlag{
				Name:    "filename",
				Aliases: []string{"f"},
				Usage:   "Filename of file which is output. When this was not used, the original filename on Google Drive is used.",
			},
			&cli.StringFlag{
				Name:    "mimetype",
				Aliases: []string{"m"},
				Usage:   "Optional MIME type filter when downloading files from a folder. Supports wildcards (e.g. '-m \"image/*,application/pdf\"').",
			},
			&cli.StringFlag{
				Name:    "conflict",
				Aliases: []string{"cf"},
				Usage:   "Conflict resolution strategy when a file already exists: 'prompt', 'skip', 'overwrite', 'newer', 'rename'. Defaults to 'prompt' in terminal.",
				Value:   "prompt",
			},
			&cli.StringFlag{
				Name:    "resumabledownload",
				Aliases: []string{"r"},
				Usage:   "File is downloaded as the resumable download. For example, when '-r 1m' is used, the size of 1 MB is downloaded and create new file or append the existing file. API key is required.",
			},
			&cli.BoolFlag{
				Name:    "NoProgress",
				Aliases: []string{"np"},
				Usage:   "When this option is used, the progression is not shown.",
			},
			&cli.BoolFlag{
				Name:    "overwrite",
				Aliases: []string{"o"},
				Usage:   "Legacy flag. Overwrite existing files (same as --conflict overwrite).",
			},
			&cli.BoolFlag{
				Name:    "skip",
				Aliases: []string{"s"},
				Usage:   "Legacy flag. Skip existing files (same as --conflict skip).",
			},
			&cli.BoolFlag{
				Name:    "fileinf",
				Aliases: []string{"i"},
				Usage:   "Retrieve file information. API key is required.",
			},
			&cli.StringFlag{
				Name:    "apikey",
				Aliases: []string{"key"},
				Usage:   "API key is used to retrieve file list from shared folder and file information.",
			},
			&cli.BoolFlag{
				Name:    "no-apikey",
				Aliases: []string{"nk"},
				Usage:   "Explicitly ignore the API key even if it is set via environment variable or flag. Forces anonymous access mode.",
			},
			&cli.StringFlag{
				Name:    "directory",
				Aliases: []string{"d"},
				Usage:   "Directory for saving downloaded files. When this is not used, the files are saved to the current working directory.",
			},
			&cli.BoolFlag{
				Name:    "notcreatetopdirectory",
				Aliases: []string{"ntd"},
				Usage:   "When this option is NOT used (default situation), when a folder including subfolders is downloaded, the top folder which is downloaded is created as the top directory under the working directory.",
			},
			&cli.BoolFlag{
				Name:    "zip",
				Aliases: []string{"z"},
				Usage:   "Download folder as a single ZIP archive (for folder downloads).",
			},
			&cli.BoolFlag{
				Name:    "skiperror",
				Aliases: []string{"se"},
				Usage:   "When the files are downloaded from the folder, if an error occurs, the error is skipped by this option.",
			},
			&cli.IntFlag{
				Name:    "concurrency",
				Aliases: []string{"c"},
				Usage:   "Number of concurrent downloads when fetching multiple files (e.g. from a folder or stdin).",
				Value:   5,
			},
			&cli.StringFlag{
				Name:    "proxy",
				Aliases: []string{"p"},
				Usage:   "Optional HTTP/HTTPS proxy URL.",
			},
			&cli.BoolFlag{
				Name:    "verbose",
				Aliases: []string{"v"},
				Usage:   "Output detailed diagnostic logs to stderr.",
			},
			&cli.IntFlag{
				Name:  "retry",
				Usage: "Max retry attempts for network errors.",
				Value: 0,
			},
			&cli.IntFlag{
				Name:  "retry-delay",
				Usage: "Base delay in seconds for exponential backoff.",
				Value: 2,
			},
			&cli.BoolFlag{
				Name:    "json",
				Aliases: []string{"j"},
				Usage:   "Output structured JSON results.",
			},
		},
		Action: handler,
	}
	return app
}

// Run : Main execution proxy for CLI commands
func Run(args []string) {
	app := createHelp()
	if err := app.Run(args); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
