package goodls

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestSaveFileResultJSONEscapesFilename(t *testing.T) {
	dir := t.TempDir()
	name := `a"b\c.txt`
	p := &Para{
		Disp:             true,
		DownloadBytes:    -1,
		Filename:         name,
		Kind:             "file",
		WorkDir:          dir,
		ConflictStrategy: "overwrite",
		ResultJSONs:      &[]string{},
		mu:               &sync.Mutex{},
	}
	res := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"Content-Disposition": []string{"attachment"},
			"Content-Type":        []string{"text/plain"},
		},
		Body:          io.NopCloser(strings.NewReader("hello")),
		ContentLength: 5,
	}
	if err := p.saveFile(res); err != nil {
		t.Fatalf("saveFile failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
		t.Fatalf("downloaded file missing: %v", err)
	}
	if len(*p.ResultJSONs) != 1 {
		t.Fatalf("expected 1 result, got %d", len(*p.ResultJSONs))
	}
	var got struct {
		Filename string `json:"Filename"`
		FileSize int64  `json:"FileSize"`
	}
	if err := json.Unmarshal([]byte((*p.ResultJSONs)[0]), &got); err != nil {
		t.Fatalf("result is not valid JSON: %v\n%s", err, (*p.ResultJSONs)[0])
	}
	if got.Filename != name || got.FileSize != 5 {
		t.Fatalf("unexpected result: %+v", got)
	}
}
