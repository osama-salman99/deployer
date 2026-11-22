package engine

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// ---------- Deploy checking its own restart ----------
//
// The process that deploys vps-health is the one being replaced, so it cannot
// wait for the new binary. Instead, just before restarting, it starts a small
// independent checker as its own systemd unit. If the new binary has not answered
// with the new version by the deadline, the checker puts the previous binary
// back, restores the deployed-tag marker, leaves a note, and restarts the unit.
// The restored binary reads that note on start-up (CheckSelfRollback) and records
// the release as failed, so the poller backs off instead of redeploying it.

const selfCheckSeconds = 90

func selfRollbackNote(s Service) string {
	return filepath.Join(stateDir(s), ".self-rollback")
}

// selfCheckScript is the checker's shell script. Values are passed as positional
// arguments, never spliced into the script text.
//
// systemd runs it, and systemd rewrites every "${...}" in a command line with its
// own environment (blank here) and turns "$$" into "$" before the shell sees it.
// So the script uses neither: plain "$name" inside a word is left alone, and the
// tenth argument is read with shift rather than "${10}" (which left the rollback
// note empty).
const selfCheckScript = `
url="$1"; want="$2"; deadline="$3"; backup="$4"; target="$5"; tagfile="$6"; prevtag="$7"; note="$8"; unit="$9"; shift 9; failed="$1"
end=$(( $(date +%s) + deadline ))
while [ "$(date +%s)" -lt "$end" ]; do
  sleep 3
  if curl -fsS --max-time 3 "$url" 2>/dev/null | grep -q "\"version\":\"$want\""; then
    echo "self-check: $want is up"
    exit 0
  fi
done
echo "self-check: $want did not answer within $deadline seconds, restoring the previous binary"
[ -s "$backup" ] || { echo "self-check: backup $backup is missing, cannot roll back"; exit 1; }
cp -f "$backup" "$target.restore" && chmod 755 "$target.restore" && mv -f "$target.restore" "$target" || exit 1
[ -n "$prevtag" ] && printf '%s' "$prevtag" > "$tagfile"
printf '%s' "$failed" > "$note"
systemctl restart "$unit"
`

// startSelfCheck launches the checker. A failure to launch is logged and the
// deploy goes ahead: the checker is a safety net, not a gate.
var startSelfCheck = func(s Service, tag, backup string) {
	if backup == "" {
		log.Printf("deployer: %s %s: no previous binary to fall back on, self-check skipped", s.Name, tag)
		return
	}
	unit := fmt.Sprintf("deploy-selfcheck-%d", time.Now().Unix())
	args := []string{"--unit=" + unit, "--collect", "--quiet", "/bin/sh", "-c", selfCheckScript, "selfcheck",
		selfHealthURL(s), versionOf(tag), fmt.Sprint(selfCheckSeconds), backup, s.Target,
		deployedTagPath(s), deployedTag(s), selfRollbackNote(s), s.Unit, tag}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "systemd-run", args...).CombinedOutput(); err != nil {
		log.Printf("deployer: %s %s: could not start the self-check: %v: %s", s.Name, tag, err, strings.TrimSpace(string(out)))
		return
	}
	log.Printf("deployer: %s %s: self-check %s watching the restart", s.Name, tag, unit)
}

func selfHealthURL(s Service) string {
	if s.HealthURL != "" {
		return s.HealthURL
	}
	return "http://127.0.0.1:8202/version"
}

// CheckSelfRollback runs at start-up. If the self-check had to restore this
// binary, it records the release that failed so the poller backs off from it,
// and pages.
func CheckSelfRollback() {
	if !active() {
		return // the note is Deploy's to read once it is in charge; leave it there
	}
	for _, s := range Get().Services {
		if !isSelf(s) {
			continue
		}
		b, err := os.ReadFile(selfRollbackNote(s))
		if err != nil {
			return
		}
		os.Remove(selfRollbackNote(s))
		tag := strings.TrimSpace(string(b))
		if tag == "" {
			return
		}
		log.Printf("deployer: %s %s did not come up — the self-check restored the previous version", s.Name, tag)
		markFailed(s, tag, errors.New("the new version did not answer within 90 s, so the previous one was restored"))
		return
	}
}
