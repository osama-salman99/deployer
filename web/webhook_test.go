package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/osama-salman99/deployer/engine"
)

func signed(event, body, secret string) *http.Request {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r := httptest.NewRequest(http.MethodPost, "/hooks/github", strings.NewReader(body))
	r.Header.Set("X-GitHub-Event", event)
	r.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	return r
}

func TestTheWebhookTrustsOnlyItsSignature(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	call := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		handleWebhook(w, r)
		return w
	}
	if w := call(signed("ping", `{}`, "sec")); w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no secret set: %d, want 503", w.Code)
	}
	if err := engine.SetConfigForTest(engine.Config{WebhookSecret: "sec"}); err != nil {
		t.Fatal(err)
	}
	if w := call(signed("ping", `{}`, "wrong")); w.Code != http.StatusUnauthorized {
		t.Fatalf("a bad signature: %d, want 401", w.Code)
	}
	if w := call(signed("ping", `{}`, "sec")); w.Code != http.StatusOK || w.Body.String() != "pong" {
		t.Fatalf("ping: %d %q", w.Code, w.Body.String())
	}
	body := `{"action":"published","release":{"tag_name":"v2-abc"},"repository":{"full_name":"o/nobody"}}`
	if w := call(signed("release", body, "sec")); w.Code != http.StatusNotFound {
		t.Fatalf("a release of an unknown repo: %d, want 404", w.Code)
	}
}

// Strangers who start deliveries and never finish them: they are cut off, hold little meanwhile,
// and a real one gets through as soon as they are gone.
func TestUnfinishedDeliveriesCannotFillTheMemory(t *testing.T) {
	defer engine.ForTest(t.TempDir(), true)()
	if err := engine.SetConfigForTest(engine.Config{WebhookSecret: "sec"}); err != nil {
		t.Fatal(err)
	}
	old := deliveryTime
	deliveryTime = time.Second
	defer func() { deliveryTime = old }()
	srv := httptest.NewServer(http.HandlerFunc(handleWebhook))
	t.Cleanup(srv.Close) // after the unfinished calls below are closed, or it would wait for them

	// start sends the head of a delivery and part of its body, and returns the first line of the answer.
	start := func(length int, signature string) <-chan string {
		c, err := net.Dial("tcp", srv.Listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		fmt.Fprintf(c, "POST /hooks/github HTTP/1.1\r\nHost: x\r\nContent-Length: %d\r\n%s\r\n{", length, signature)
		answer := make(chan string, 1)
		go func() {
			c.SetReadDeadline(time.Now().Add(10 * time.Second))
			b := make([]byte, 12)
			io.ReadFull(c, b)
			answer <- string(b)
		}()
		return answer
	}
	within := func(what string, answer <-chan string, d time.Duration, want string) {
		t.Helper()
		select {
		case got := <-answer:
			if got != "HTTP/1.1 "+want {
				t.Fatalf("%s: %q, want %s", what, got, want)
			}
		case <-time.After(d):
			t.Fatalf("%s: no answer after %v, want %s", what, d, want)
		}
	}
	made := "X-Hub-Signature-256: sha256=" + strings.Repeat("ab", 32) + "\r\n"

	within("no signature", start(20<<20, ""), deliveryTime/2, "401")
	within("no signature and a small body that never comes", start(1000, ""), 5*deliveryTime, "401")
	within("larger than any delivery", start(26<<20, made), deliveryTime/2, "413")
	first := start(20<<20, made)
	time.Sleep(100 * time.Millisecond)
	within("a second large one beside it", start(20<<20, made), deliveryTime/2, "503")
	within("the large one that never ends", first, 5*deliveryTime, "408")

	w := httptest.NewRecorder()
	handleWebhook(w, signed("ping", `{"zen":"`+strings.Repeat("x", 2<<20)+`"}`, "sec"))
	if w.Code != http.StatusOK {
		t.Fatalf("a real large delivery afterwards: %d, want 200", w.Code)
	}
}
