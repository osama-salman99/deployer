package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/osama-salman99/deployer/engine"
)

// handleWebhook receives GitHub's deliveries, signed with the shared secret. A published
// release goes in the deploy queue; pushes and build events make the builds watcher look
// now, so the page shows a push the moment it lands.
func handleWebhook(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// From here, as a refusal too waits for a small body that is still on its way.
	conn := http.NewResponseController(w)
	conn.SetReadDeadline(time.Now().Add(deliveryTime))
	secret := engine.WebhookSecret()
	if secret == "" {
		http.Error(w, "webhook secret not configured", http.StatusServiceUnavailable)
		return
	}
	signature, ok := signatureOf(r)
	if !ok {
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	body, status := readDelivery(w, r)
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}
	conn.SetReadDeadline(time.Time{})
	if !validSignature(body, signature, secret) {
		log.Printf("deployer: webhook rejected (bad signature) from %s", r.RemoteAddr)
		http.Error(w, "bad signature", http.StatusUnauthorized)
		return
	}
	event := r.Header.Get("X-GitHub-Event")
	switch event {
	case "ping":
		fmt.Fprint(w, "pong")
		return
	case "push", "workflow_run", "workflow_job":
		var p struct {
			Ref        string `json:"ref"`
			Deleted    bool   `json:"deleted"`
			Action     string `json:"action"`
			Repository struct {
				FullName string `json:"full_name"`
			} `json:"repository"`
			WorkflowJob struct {
				Labels []string `json:"labels"`
			} `json:"workflow_job"`
		}
		if json.Unmarshal(body, &p) == nil {
			engine.Pushed(event, p.Repository.FullName, p.Ref, p.Action, p.Deleted, p.WorkflowJob.Labels)
		}
		w.WriteHeader(http.StatusOK)
		return
	case "release":
	default:
		w.WriteHeader(http.StatusOK)
		return
	}
	var p struct {
		Action  string `json:"action"`
		Release struct {
			TagName string `json:"tag_name"`
		} `json:"release"`
		Repository struct {
			FullName string `json:"full_name"`
		} `json:"repository"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		http.Error(w, "invalid payload", http.StatusBadRequest)
		return
	}
	if p.Action != "published" {
		w.WriteHeader(http.StatusOK)
		return
	}
	status, msg := engine.Released(p.Repository.FullName, p.Release.TagName)
	w.WriteHeader(status)
	fmt.Fprint(w, msg)
}

// Anyone can send a delivery, and whose it is shows only once all of it is here: the signature
// covers the whole body. So until then it may take only this much memory and time, all senders
// together. One turned away is not lost: the poller finds the release.
const (
	usualDelivery = 1 << 20  // what a release, push or build event stays well under
	maxDelivery   = 25 << 20 // GitHub's largest
)

var (
	deliveryTime = 20 * time.Second
	usualRoom    = make(chan struct{}, 16)
	largeRoom    = make(chan struct{}, 1) // also for one that does not say how long it is
)

// readDelivery reads the body, or answers the status to refuse the delivery with.
func readDelivery(w http.ResponseWriter, r *http.Request) ([]byte, int) {
	if r.ContentLength > maxDelivery {
		return nil, http.StatusRequestEntityTooLarge
	}
	room, limit := usualRoom, int64(usualDelivery)
	if r.ContentLength < 0 || r.ContentLength > usualDelivery {
		room, limit = largeRoom, maxDelivery
	}
	select {
	case room <- struct{}{}:
		defer func() { <-room }()
	default:
		return nil, http.StatusServiceUnavailable
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, limit))
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		return nil, http.StatusRequestEntityTooLarge
	case errors.Is(err, os.ErrDeadlineExceeded):
		return nil, http.StatusRequestTimeout
	case err != nil:
		return nil, http.StatusBadRequest
	}
	return body, 0
}

// signatureOf is the signature a delivery carries; false when it has none of the right shape.
func signatureOf(r *http.Request) ([]byte, bool) {
	given, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature-256"), "sha256=")
	if !ok || len(given) != hex.EncodedLen(sha256.Size) {
		return nil, false
	}
	sum, err := hex.DecodeString(given)
	return sum, err == nil
}

func validSignature(body, signature []byte, secret string) bool {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), signature)
}
