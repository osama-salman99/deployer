package web

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// readEvent returns the next data line of the stream, skipping the retry line and comments.
func readEvent(t *testing.T, sc *bufio.Scanner, within time.Duration) string {
	t.Helper()
	got := make(chan string, 1)
	go func() {
		for sc.Scan() {
			if l := sc.Text(); strings.HasPrefix(l, "data: ") {
				got <- strings.TrimPrefix(l, "data: ")
				return
			}
		}
		got <- ""
	}()
	select {
	case s := <-got:
		return s
	case <-time.After(within):
		t.Fatalf("no event within %s", within)
		return ""
	}
}

// The page hears the overview at once, then each change within a moment, and only changes.
func TestLiveSendsTheOverviewAtOnceThenEachChange(t *testing.T) {
	var mu sync.Mutex
	state := map[string]string{"app": "v1"}
	oldOv, oldEvery := liveOverview, liveEvery
	liveOverview = func() any { mu.Lock(); defer mu.Unlock(); return map[string]string{"app": state["app"]} }
	liveEvery = 10 * time.Millisecond
	defer func() { liveOverview, liveEvery = oldOv, oldEvery }()

	srv := httptest.NewServer(http.HandlerFunc(handleLive))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	if ct := resp.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	sc := bufio.NewScanner(resp.Body)
	if e := readEvent(t, sc, time.Second); e != `{"app":"v1"}` {
		t.Fatalf("first event %q", e)
	}
	mu.Lock()
	state["app"] = "v2"
	mu.Unlock()
	if e := readEvent(t, sc, time.Second); e != `{"app":"v2"}` {
		t.Fatalf("after the change %q", e)
	}
	if !watchedNow() {
		t.Error("an open page did not make the samples quicker")
	}
	cancel()
	resp.Body.Close()
	// The last page gone, the loop stops and the samples slow down again.
	deadline := time.Now().Add(time.Second)
	for watchedNow() && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if watchedNow() {
		t.Error("still watched after the page left")
	}
}

func watchedNow() bool {
	hub.mu.Lock()
	defer hub.mu.Unlock()
	return hub.watch > 0
}
