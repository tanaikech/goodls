package goodls

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func setTestDriveBaseURL(t *testing.T, baseURL string) {
	t.Helper()
	orig := driveAPIBaseURL
	driveAPIBaseURL = baseURL
	t.Cleanup(func() {
		driveAPIBaseURL = orig
	})
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	origStdout := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe failed: %v", err)
	}
	os.Stdout = w

	runErr := fn()

	w.Close()
	os.Stdout = origStdout

	var buf bytes.Buffer
	if _, err := io.Copy(&buf, r); err != nil {
		t.Fatalf("failed reading captured stdout: %v", err)
	}
	r.Close()
	return buf.String(), runErr
}

func TestSingleFileInfAndShowFileInfJSON(t *testing.T) {
	var gotPath string
	var gotQuery map[string]string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotQuery = map[string]string{
			"alt":               r.URL.Query().Get("alt"),
			"prettyPrint":       r.URL.Query().Get("prettyPrint"),
			"supportsAllDrives": r.URL.Query().Get("supportsAllDrives"),
			"fields":            r.URL.Query().Get("fields"),
			"key":               r.URL.Query().Get("key"),
		}
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{
			"createdTime": "2026-01-01T00:00:00.000Z",
			"id": "file-123",
			"md5Checksum": "d41d8cd98f00b204e9800998ecf8427e",
			"mimeType": "application/pdf",
			"modifiedTime": "2026-01-02T00:00:00.000Z",
			"name": "report.pdf",
			"owners": [
				{
					"displayName": "Alice",
					"emailAddress": "alice@example.com",
					"kind": "drive#user",
					"me": true,
					"permissionId": "perm-1",
					"photoLink": "https://example.com/photo.png"
				}
			],
			"parents": ["folder-parent"],
			"shared": true,
			"size": "12345",
			"webContentLink": "https://drive.google.com/uc?id=file-123&export=download",
			"webViewLink": "https://drive.google.com/file/d/file-123/view"
		}`)
	}))
	defer srv.Close()
	setTestDriveBaseURL(t, srv.URL+"/drive/v3")

	p := &Para{
		APIKey: "TEST_API_KEY",
		ID:     "file-123",
		mu:     &sync.Mutex{},
	}

	out, err := captureStdout(t, func() error {
		return p.showFileInf()
	})
	if err != nil {
		t.Fatalf("showFileInf returned error: %v", err)
	}

	if gotPath != "/drive/v3/files/file-123" {
		t.Errorf("unexpected path: got %q, want %q", gotPath, "/drive/v3/files/file-123")
	}
	if gotQuery["supportsAllDrives"] != "true" {
		t.Errorf("expected supportsAllDrives=true, got %q", gotQuery["supportsAllDrives"])
	}
	if gotQuery["key"] != "TEST_API_KEY" {
		t.Errorf("expected key=TEST_API_KEY, got %q", gotQuery["key"])
	}
	if gotQuery["fields"] != driveFileInfFields {
		t.Errorf("unexpected fields: got %q, want %q", gotQuery["fields"], driveFileInfFields)
	}

	trimmed := strings.TrimSpace(out)
	if !strings.Contains(trimmed, `"size":"12345"`) {
		t.Errorf("expected size encoded as JSON string \"size\":\"12345\", got: %s", trimmed)
	}

	var decoded DriveFile
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		t.Fatalf("failed to unmarshal showFileInf JSON: %v", err)
	}
	if decoded.Id != "file-123" || decoded.Name != "report.pdf" || decoded.Size != 12345 {
		t.Errorf("unexpected decoded file: %+v", decoded)
	}
	if len(decoded.Owners) != 1 || decoded.Owners[0].DisplayName != "Alice" || decoded.Owners[0].EmailAddress != "alice@example.com" || !decoded.Owners[0].Me {
		t.Errorf("unexpected decoded owners: %+v", decoded.Owners)
	}
}

func TestFolderListSharedRecursiveDFSAndPagination(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Query().Get("key") != "KEY_SHARED" {
			t.Errorf("missing/wrong api key: %q", r.URL.Query().Get("key"))
		}
		if r.URL.Query().Get("supportsAllDrives") != "true" {
			t.Errorf("expected supportsAllDrives=true")
		}

		if r.URL.Path == "/drive/v3/files/root-id" {
			io.WriteString(w, `{
				"id": "root-id",
				"name": "TopShared",
				"mimeType": "application/vnd.google-apps.folder",
				"shared": true
			}`)
			return
		}

		if r.URL.Path != "/drive/v3/files" {
			http.NotFound(w, r)
			return
		}

		if r.URL.Query().Get("includeItemsFromAllDrives") != "true" {
			t.Errorf("expected includeItemsFromAllDrives=true")
		}
		if r.URL.Query().Get("pageSize") != "1000" {
			t.Errorf("expected pageSize=1000, got %q", r.URL.Query().Get("pageSize"))
		}
		if r.URL.Query().Get("orderBy") != "name" {
			t.Errorf("expected orderBy=name, got %q", r.URL.Query().Get("orderBy"))
		}
		if r.URL.Query().Get("corpora") != "" || r.URL.Query().Get("driveId") != "" {
			t.Errorf("did not expect corpora/driveId when DriveId is empty")
		}

		q := r.URL.Query().Get("q")
		pageToken := r.URL.Query().Get("pageToken")

		switch {
		// Folder queries
		case q == "'root-id' in parents and mimeType='application/vnd.google-apps.folder' and trashed=false" && pageToken == "":
			io.WriteString(w, `{"files":[{"id":"sub-a","name":"SubA","mimeType":"application/vnd.google-apps.folder","parents":["root-id"]}],"nextPageToken":"fp2"}`)
		case q == "'root-id' in parents and mimeType='application/vnd.google-apps.folder' and trashed=false" && pageToken == "fp2":
			io.WriteString(w, `{"files":[{"id":"sub-b","name":"SubB","mimeType":"application/vnd.google-apps.folder","parents":["root-id"]}]}`)
		case q == "'sub-a' in parents and mimeType='application/vnd.google-apps.folder' and trashed=false":
			io.WriteString(w, `{"files":[{"id":"sub-a1","name":"SubA1","mimeType":"application/vnd.google-apps.folder","parents":["sub-a"]}]}`)
		case q == "'sub-a1' in parents and mimeType='application/vnd.google-apps.folder' and trashed=false":
			io.WriteString(w, `{"files":[]}`)
		case q == "'sub-b' in parents and mimeType='application/vnd.google-apps.folder' and trashed=false":
			io.WriteString(w, `{"files":[]}`)

		// File queries
		case q == "'root-id' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false" && pageToken == "":
			io.WriteString(w, `{"files":[{"id":"f1","name":"a.txt","mimeType":"text/plain","size":"10"}],"nextPageToken":"p2"}`)
		case q == "'root-id' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false" && pageToken == "p2":
			io.WriteString(w, `{"files":[{"id":"f2","name":"b.txt","mimeType":"text/plain","size":"20"}]}`)
		case q == "'sub-a' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false":
			io.WriteString(w, `{"files":[{"id":"f3","name":"c.txt","mimeType":"text/plain","size":"30"}]}`)
		case q == "'sub-a1' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false":
			io.WriteString(w, `{"files":[{"id":"f4","name":"d.txt","mimeType":"text/plain","size":"40"}]}`)
		case q == "'sub-b' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false":
			io.WriteString(w, `{"files":[]}`)
		default:
			t.Errorf("unexpected query: q=%q pageToken=%q", q, pageToken)
			io.WriteString(w, `{"files":[]}`)
		}
	}))
	defer srv.Close()
	setTestDriveBaseURL(t, srv.URL+"/drive/v3")

	p := &Para{
		APIKey:      "KEY_SHARED",
		SearchID:    "root-id",
		ShowFileInf: true,
		mu:          &sync.Mutex{},
	}

	out, err := captureStdout(t, func() error {
		return p.getFilesFromFolder()
	})
	if err != nil {
		t.Fatalf("getFilesFromFolder returned error: %v", err)
	}

	trimmed := strings.TrimSpace(out)
	// Empty subfolder SubB must encode "files":null (no omitempty on FileListEle.Files)
	if !strings.Contains(trimmed, `"files":null`) {
		t.Errorf("expected empty subfolder to serialize \"files\":null, got: %s", trimmed)
	}
	if !strings.Contains(trimmed, `"size":"10"`) {
		t.Errorf("expected file size encoded as string, got: %s", trimmed)
	}

	var fl FileListDl
	if err := json.Unmarshal([]byte(trimmed), &fl); err != nil {
		t.Fatalf("failed to decode FileListDl JSON: %v", err)
	}
	if fl.TotalNumberOfFolders != 4 {
		t.Errorf("TotalNumberOfFolders: got %d, want 4 (including root)", fl.TotalNumberOfFolders)
	}
	if fl.TotalNumberOfFiles != 4 {
		t.Errorf("TotalNumberOfFiles: got %d, want 4", fl.TotalNumberOfFiles)
	}
	if fl.FolderTree.Folders[0] != "root-id" || fl.FolderTree.Names[0] != "TopShared" {
		t.Errorf("FolderTree index 0 must be root, got folder=%q name=%q", fl.FolderTree.Folders[0], fl.FolderTree.Names[0])
	}
	// Verify DFS batch order: root-id, sub-a, sub-b (batch from root), sub-a1 (batch from sub-a)
	wantFolders := []string{"root-id", "sub-a", "sub-b", "sub-a1"}
	if len(fl.FolderTree.Folders) != len(wantFolders) {
		t.Fatalf("unexpected folder count: got %v, want %v", fl.FolderTree.Folders, wantFolders)
	}
	for i, want := range wantFolders {
		if fl.FolderTree.Folders[i] != want {
			t.Errorf("FolderTree.Folders[%d]: got %q, want %q", i, fl.FolderTree.Folders[i], want)
		}
	}
	// Verify deepest path IDs are not corrupted by slice aliasing
	wantDeep := []string{"root-id", "sub-a", "sub-a1"}
	gotDeep := fl.FolderTree.IDs[3]
	if len(gotDeep) != len(wantDeep) {
		t.Fatalf("unexpected deep IDs: got %v, want %v", gotDeep, wantDeep)
	}
	for i := range wantDeep {
		if gotDeep[i] != wantDeep[i] {
			t.Errorf("deep IDs[%d]: got %q, want %q", i, gotDeep[i], wantDeep[i])
		}
	}
}

func TestFolderListSharedDriveAllFoldersAndMimeFilter(t *testing.T) {
	var sawAllFoldersQuery bool
	var sawMimeFilterQuery bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/drive/v3/files/sd-root" {
			io.WriteString(w, `{
				"id": "sd-root",
				"name": "TeamRoot",
				"mimeType": "application/vnd.google-apps.folder",
				"shared": false,
				"driveId": "drive-999"
			}`)
			return
		}

		if r.URL.Path != "/drive/v3/files" {
			http.NotFound(w, r)
			return
		}

		if r.URL.Query().Get("corpora") != "drive" || r.URL.Query().Get("driveId") != "drive-999" {
			t.Errorf("expected corpora=drive&driveId=drive-999, got corpora=%q driveId=%q",
				r.URL.Query().Get("corpora"), r.URL.Query().Get("driveId"))
		}

		q := r.URL.Query().Get("q")
		switch q {
		case "mimeType='application/vnd.google-apps.folder' and trashed=false":
			sawAllFoldersQuery = true
			io.WriteString(w, `{"files":[
				{"id":"child-1","name":"Child1","mimeType":"application/vnd.google-apps.folder","parents":["sd-root"]},
				{"id":"grand-1","name":"Grand1","mimeType":"application/vnd.google-apps.folder","parents":["child-1"]},
				{"id":"unrelated","name":"Other","mimeType":"application/vnd.google-apps.folder","parents":["elsewhere"]}
			]}`)
		case "'sd-root' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false and (mimeType='application/pdf' or mimeType='image/png')":
			sawMimeFilterQuery = true
			io.WriteString(w, `{"files":[{"id":"pdf-1","name":"doc.pdf","mimeType":"application/pdf","size":"500"}]}`)
		case "'child-1' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false and (mimeType='application/pdf' or mimeType='image/png')":
			io.WriteString(w, `{"files":[]}`)
		case "'grand-1' in parents and mimeType != 'application/vnd.google-apps.folder' and trashed=false and (mimeType='application/pdf' or mimeType='image/png')":
			io.WriteString(w, `{"files":[{"id":"png-1","name":"img.png","mimeType":"image/png","size":"800"}]}`)
		default:
			t.Errorf("unexpected query: %q", q)
			io.WriteString(w, `{"files":[]}`)
		}
	}))
	defer srv.Close()
	setTestDriveBaseURL(t, srv.URL+"/drive/v3")

	fl, err := getDriveFileList(srv.Client(), "KEY_SD", "sd-root", []string{"application/pdf", "image/png"})
	if err != nil {
		t.Fatalf("getDriveFileList returned error: %v", err)
	}
	if !sawAllFoldersQuery {
		t.Errorf("expected all-folders query for Shared=false")
	}
	if !sawMimeFilterQuery {
		t.Errorf("expected MIME filter query")
	}
	if fl.TotalNumberOfFolders != 3 {
		t.Errorf("TotalNumberOfFolders: got %d, want 3 (unrelated folder excluded)", fl.TotalNumberOfFolders)
	}
	if fl.TotalNumberOfFiles != 2 {
		t.Errorf("TotalNumberOfFiles: got %d, want 2", fl.TotalNumberOfFiles)
	}
	if fl.FolderTree.Folders[0] != "sd-root" || fl.FolderTree.Folders[1] != "child-1" || fl.FolderTree.Folders[2] != "grand-1" {
		t.Errorf("unexpected folder tree: %+v", fl.FolderTree)
	}
}

func TestNotCreateTopDirectory(t *testing.T) {
	workDir := t.TempDir()
	fl := &FileListDl{
		SearchedFolder: &DriveFile{Id: "root-id", Name: "TopDir"},
		FolderTree: &FolderTree{
			Folders: []string{"root-id", "sub-1"},
			Names:   []string{"TopDir", "SubDir"},
			IDs: [][]string{
				{"root-id"},
				{"root-id", "sub-1"},
			},
		},
		FileList: []FileListEle{
			{FolderTree: []string{"root-id"}, Files: nil},
			{FolderTree: []string{"root-id", "sub-1"}, Files: nil},
		},
		TotalNumberOfFolders: 2,
		TotalNumberOfFiles:   0,
	}

	p := &Para{
		WorkDir:               workDir,
		Notcreatetopdirectory: true,
		Disp:                  true,
		Concurrency:           1,
		ResultJSONs:           &[]string{},
		mu:                    &sync.Mutex{},
	}

	if err := p.initDownload(fl); err != nil {
		t.Fatalf("initDownload returned error: %v", err)
	}

	if _, err := os.Stat(filepath.Join(workDir, "TopDir")); !os.IsNotExist(err) {
		t.Errorf("expected TopDir NOT to be created when Notcreatetopdirectory=true")
	}
	info, err := os.Stat(filepath.Join(workDir, "SubDir"))
	if err != nil || !info.IsDir() {
		t.Errorf("expected SubDir to be created directly under workDir, err=%v", err)
	}
}

func TestProxyPreservesAPIKey(t *testing.T) {
	var proxyHit bool
	var proxiedKey string
	var proxiedSupportsAllDrives string

	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHit = true
		proxiedKey = r.URL.Query().Get("key")
		proxiedSupportsAllDrives = r.URL.Query().Get("supportsAllDrives")
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"id":"proxied-file","name":"proxied.bin","size":"42"}`)
	}))
	defer proxySrv.Close()

	// Point driveAPIBaseURL to a plain HTTP target so Go's http.Transport sends the full request to the HTTP proxy.
	setTestDriveBaseURL(t, "http://drive.example.invalid/drive/v3")

	p := &Para{
		APIKey: "PROXY_SECRET_KEY",
		Proxy:  proxySrv.URL,
		ID:     "proxied-file",
		mu:     &sync.Mutex{},
	}

	file, err := p.getFileInfFromP()
	if err != nil {
		t.Fatalf("getFileInfFromP through proxy failed: %v", err)
	}
	if !proxyHit {
		t.Fatalf("expected request to go through proxy")
	}
	if proxiedKey != "PROXY_SECRET_KEY" {
		t.Errorf("expected key=PROXY_SECRET_KEY through proxy, got %q", proxiedKey)
	}
	if proxiedSupportsAllDrives != "true" {
		t.Errorf("expected supportsAllDrives=true through proxy, got %q", proxiedSupportsAllDrives)
	}
	if file.Id != "proxied-file" || file.Size != 42 {
		t.Errorf("unexpected file metadata: %+v", file)
	}
}

func TestDriveAPIErrorResponsesReturnError(t *testing.T) {
	t.Run("SingleFile404JSONError", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			io.WriteString(w, `{"error":{"code":404,"message":"File not found: missing-id."}}`)
		}))
		defer srv.Close()
		setTestDriveBaseURL(t, srv.URL+"/drive/v3")

		_, err := getDriveFileInf(srv.Client(), "KEY", "missing-id", driveFileInfFields)
		if err == nil {
			t.Fatal("expected error for HTTP 404, got nil")
		}
		if !strings.Contains(err.Error(), "HTTP 404") || !strings.Contains(err.Error(), "File not found: missing-id.") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("FolderList403ErrorNoExit", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/drive/v3/files/folder-1" {
				io.WriteString(w, `{"id":"folder-1","name":"F1","shared":true}`)
				return
			}
			w.WriteHeader(http.StatusForbidden)
			io.WriteString(w, `{"error":{"code":403,"message":"API key not valid."}}`)
		}))
		defer srv.Close()
		setTestDriveBaseURL(t, srv.URL+"/drive/v3")

		_, err := getDriveFileList(srv.Client(), "BAD_KEY", "folder-1", nil)
		if err == nil {
			t.Fatal("expected error for HTTP 403 during folder listing, got nil")
		}
		if !strings.Contains(err.Error(), "HTTP 403") || !strings.Contains(err.Error(), "API key not valid.") {
			t.Errorf("unexpected error message: %v", err)
		}
	})

	t.Run("PlainText500Error", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
			io.WriteString(w, "upstream failure")
		}))
		defer srv.Close()
		setTestDriveBaseURL(t, srv.URL+"/drive/v3")

		_, err := getDriveFileInf(srv.Client(), "KEY", "id-500", driveFileInfFields)
		if err == nil {
			t.Fatal("expected error for HTTP 500, got nil")
		}
		if !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "upstream failure") {
			t.Errorf("unexpected error message: %v", err)
		}
	})
}
