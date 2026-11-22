package web

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strings"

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
	// 25 MiB, GitHub's largest delivery: the signature covers the whole body, so a smaller
	// cap cuts it and no signature would ever match.
	body, err := io.ReadAll(io.LimitReader(r.Body, 25<<20))
	if err != nil {
		http.Error(w, "cannot read body", http.StatusBadRequest)
		return
	}
	secret := engine.WebhookSecret()
	if secret == "" {
		http.Error(w, "webhook secret not configured", http.StatusServiceUnavailable)
		return
	}
	if !validSignature(body, r.Header.Get("X-Hub-Signature-256"), secret) {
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

func validSignature(body []byte, header, secret string) bool {
	const prefix = "sha256="
	if !strings.HasPrefix(header, prefix) {
		return false
	}
	want, err := hex.DecodeString(strings.TrimPrefix(header, prefix))
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return hmac.Equal(mac.Sum(nil), want)
}
