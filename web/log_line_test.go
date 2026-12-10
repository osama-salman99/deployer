package web

import (
	"bytes"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/osama-salman99/deployer/engine"
)

// An app name taken from the web address is written to the log as one quoted line, so a name
// holding a line break cannot add a made-up line to Deploy's log.
func TestAskedForLineStaysOneLine(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	defer log.SetOutput(os.Stderr)
	req := httptest.NewRequest(http.MethodPost, "/api/app/x/install", nil)
	req.SetPathValue("name", "x\ndeployer: notes deployed OK")
	req.SetPathValue("action", "install")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	handleAppAction(httptest.NewRecorder(), req)
	for _, line := range strings.Split(strings.TrimRight(buf.String(), "\n"), "\n") {
		if !strings.HasPrefix(line, "20") { // every real line starts with the log's date
			t.Fatalf("a made-up line reached the log: %q", buf.String())
		}
	}
}
