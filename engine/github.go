package engine

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Everything Deploy asks GitHub goes through these two clients, and both go through the
// hourly-limit gate (ghlimit.go). Asking with an ETag makes an unchanged answer free.

// ghClient is for questions: a stalled connection must not hang a page or the poller.
var ghClient = &http.Client{Timeout: 10 * time.Second, Transport: ghTransport{}}

// downloadClient fetches release files. It fails fast on a connection that opens and then
// goes silent, and allows a big jar the time a real transfer needs.
var downloadClient = &http.Client{
	Timeout: 10 * time.Minute,
	Transport: ghTransport{base: &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 30 * time.Second}).DialContext,
		TLSHandshakeTimeout:   30 * time.Second,
		ResponseHeaderTimeout: 60 * time.Second,
		IdleConnTimeout:       90 * time.Second,
	}},
}

func ghRequest(method, u, accept string) (*http.Request, error) {
	req, err := http.NewRequest(method, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", accept)
	if t := Stored().GitHubToken; t != "" {
		req.Header.Set("Authorization", "Bearer "+t)
	}
	return req, nil
}

// ghGet fetches u into out. With an etag it asks only for changes and reports
// changed=false (out untouched) when there are none.
func ghGet(u, etag string, out any) (string, bool, error) {
	req, err := ghRequest(http.MethodGet, u, "application/vnd.github+json")
	if err != nil {
		return "", false, err
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	resp, err := ghClient.Do(req)
	if err != nil {
		return "", false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotModified {
		return etag, false, nil
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 400))
		return "", false, &ghStatusError{code: resp.StatusCode, msg: fmt.Sprintf("github %s: %s", resp.Status, strings.TrimSpace(string(body)))}
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return "", false, err
	}
	return resp.Header.Get("ETag"), true, nil
}

// ghStatusError is GitHub answering something other than 200, with its status kept so a
// caller can tell "no such thing" from a failure.
type ghStatusError struct {
	code int
	msg  string
}

func (e *ghStatusError) Error() string { return e.msg }

// ghMissing reports whether GitHub said the thing asked for doesn't exist.
func ghMissing(err error) bool {
	var se *ghStatusError
	return errors.As(err, &se) && (se.code == http.StatusNotFound || se.code == http.StatusUnprocessableEntity)
}

func ghTime(s string) int64 {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return 0
	}
	return t.Unix()
}

// ---------- releases ----------

type ghAsset struct {
	Name string `json:"name"`
	URL  string `json:"url"` // the API address, which works for private repos with a token
}

type ghRelease struct {
	TagName   string    `json:"tag_name"`
	Published string    `json:"published_at"`
	Assets    []ghAsset `json:"assets"`
}

// fetchRelease is one release, or the newest when tag is "". A var so tests can answer.
var fetchRelease = func(repo, tag string) (ghRelease, error) {
	u := fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", repo, url.PathEscape(tag))
	if tag == "" {
		u = fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	}
	var rel ghRelease
	_, _, err := ghGet(u, "", &rel)
	return rel, err
}

func compileAsset(pattern string) (*regexp.Regexp, error) { return regexp.Compile(pattern) }

// findAsset is the release for tag and its file matching the app's pattern.
func findAsset(s Service, tag string) (ghAsset, ghRelease, error) {
	rel, err := fetchRelease(s.Repo, tag)
	if err != nil {
		return ghAsset{}, ghRelease{}, err
	}
	re, err := compileAsset(s.AssetPattern)
	if err != nil {
		return ghAsset{}, rel, fmt.Errorf("bad asset_pattern %q: %w", s.AssetPattern, err)
	}
	for _, a := range rel.Assets {
		if re.MatchString(a.Name) {
			return a, rel, nil
		}
	}
	return ghAsset{}, rel, fmt.Errorf("no asset matching %q in %s", s.AssetPattern, rel.TagName)
}

// download streams a release file to a temp file in dir ("" = the system temp dir).
func download(a ghAsset, dir string) (string, error) {
	req, err := ghRequest(http.MethodGet, a.URL, "application/octet-stream")
	if err != nil {
		return "", err
	}
	resp, err := downloadClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("asset download: %s", resp.Status)
	}
	f, err := os.CreateTemp(dir, "deploy-*")
	if err != nil {
		return "", err
	}
	defer f.Close()
	if _, err := io.Copy(f, resp.Body); err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// ---------- the newest release of each app ----------

// latestTTL is how long a looked-up newest tag stays good for drawing pages; a deploy
// always asks again.
const latestTTL = 5 * time.Minute

type latestRel struct {
	Tag       string // newest published tag; "" if never known
	Published int64  // when it came out
	Err       string // why the last look failed
	Fetched   time.Time
}

var (
	latestMu sync.Mutex
	latest   = map[string]latestRel{}
)

func latestFor(repo string) latestRel {
	latestMu.Lock()
	prev, ok := latest[repo]
	latestMu.Unlock()
	if ok && time.Since(prev.Fetched) < latestTTL {
		return prev
	}
	return refreshLatest(repo)
}

// refreshLatest always asks GitHub. A failed ask keeps the last good tag beside the error.
func refreshLatest(repo string) latestRel {
	rel, err := fetchRelease(repo, "")
	latestMu.Lock()
	defer latestMu.Unlock()
	cur := latestRel{Tag: rel.TagName, Published: ghTime(rel.Published), Fetched: time.Now()}
	if err != nil {
		cur.Tag, cur.Published, cur.Err = latest[repo].Tag, latest[repo].Published, err.Error()
	}
	latest[repo] = cur
	return cur
}

// noteRelease records a tag just published or installed: it is at least as new as any
// cached one, so the app does not look behind for the rest of the TTL.
func noteRelease(repo, tag string) {
	latestMu.Lock()
	defer latestMu.Unlock()
	prev := latest[repo]
	if prev.Tag != "" && tagNum(prev.Tag) > tagNum(tag) {
		return
	}
	cur := latestRel{Tag: tag, Published: time.Now().Unix(), Fetched: time.Now()}
	if prev.Tag == tag {
		cur.Published = prev.Published // the install of a release already known
	}
	latest[repo] = cur
}

// knownLatest is the newest release as last heard, without asking GitHub.
func knownLatest(repo string) (string, int64) {
	latestMu.Lock()
	defer latestMu.Unlock()
	return latest[repo].Tag, latest[repo].Published
}

// ---------- the code between two releases (for rollbacks) ----------

var ghCompare = func(repo, from, to string, out any) error {
	_, _, err := ghGet(fmt.Sprintf("https://api.github.com/repos/%s/compare/%s...%s", repo, url.PathEscape(from), url.PathEscape(to)), "", out)
	return err
}

var ghContent = func(repo, path, ref string) (string, error) {
	var c struct {
		Content string `json:"content"`
	}
	u := fmt.Sprintf("https://api.github.com/repos/%s/contents/%s?ref=%s", repo, strings.ReplaceAll(url.PathEscape(path), "%2F", "/"), url.QueryEscape(ref))
	if _, _, err := ghGet(u, "", &c); err != nil {
		return "", err
	}
	b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(c.Content, "\n", ""))
	return string(b), err
}
