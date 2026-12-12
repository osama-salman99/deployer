package engine

import (
	"errors"
	"testing"
)

// The apps as they are set up today must all still pass.
func TestCheckServiceKeepsTodaysApps(t *testing.T) {
	ok := []Service{
		{Name: "trains", Repo: "someone/trains", Unit: "trains@.service", Kind: KindJar,
			Target: "/opt/trains/app.jar", AssetPattern: `\.jar$`, HealthURL: "http://localhost:9041/actuator/health",
			PublicURL: "https://transport.example.test", Slots: true, Upstream: "127.0.0.1:9040"},
		{Name: "osmosis-index", Repo: "someone/osmosis-index", Kind: KindTarball, Target: "/var/www/osmosis",
			AssetPattern: `\.tar\.gz$`, HealthURL: "https://example.test/version.json", PublicURL: "https://example.test"},
		{Name: "deploy", Repo: "osama-salman99/deployer", Unit: "deploy.service", Kind: KindBinary, Target: "/opt/deploy/deploy",
			AssetPattern: `^deploy$`, HealthURL: "http://127.0.0.1:8202/version", PublicURL: "https://deploy.example.test"},
	}
	for _, s := range ok {
		if err := checkService(s); err != nil {
			t.Errorf("%s refused: %v", s.Name, err)
		}
	}
}

// Each of these ends up in Caddy's import, a unit name or a path: odd characters must be refused.
func TestCheckServiceRefusesOddValues(t *testing.T) {
	base := Service{Name: "notes", Repo: "someone/notes", Unit: "notes@.service", Kind: KindJar,
		Target: "/opt/notes/app.jar", AssetPattern: `\.jar$`, HealthURL: "http://localhost:9011/actuator/health",
		PublicURL: "https://notes.example.test", Slots: true, Upstream: "127.0.0.1:9010"}
	bad := map[string]func(*Service){
		"newline in name":     func(s *Service) { s.Name = "notes\n}\nimport /etc/x" },
		"brace in name":       func(s *Service) { s.Name = "notes{" },
		"dots name":           func(s *Service) { s.Name = ".." },
		"capital name":        func(s *Service) { s.Name = "Cart" },
		"repo extra slash":    func(s *Service) { s.Repo = "someone/notes/x" },
		"repo newline":        func(s *Service) { s.Repo = "someone/notes\n" },
		"unit option":         func(s *Service) { s.Unit = "--now" },
		"unit no suffix":      func(s *Service) { s.Unit = "notes" },
		"target dotdot":       func(s *Service) { s.Target = "/opt/notes/../../etc/passwd" },
		"target newline":      func(s *Service) { s.Target = "/opt/notes/app.jar\n" },
		"health not web":      func(s *Service) { s.HealthURL = "file:///etc/passwd" },
		"repo dotdot name":    func(s *Service) { s.Repo = "someone/.." },
		"repo dot owner":      func(s *Service) { s.Repo = "./notes" },
		"target in /etc":      func(s *Service) { s.Target = "/etc/cron.d/notes" },
		"target in /usr":      func(s *Service) { s.Target = "/usr/local/bin/notes" },
		"target is /opt":      func(s *Service) { s.Target = "/opt" },
		"target is /var/www":  func(s *Service) { s.Target = "/var/www" },
		"target near /opt":    func(s *Service) { s.Target = "/optx/notes/app.jar" },
		"public with newline": func(s *Service) { s.PublicURL = "https://notes.example.test\n}" },
		"upstream elsewhere":  func(s *Service) { s.Upstream = "10.0.0.5:9010" },
		"upstream brace":      func(s *Service) { s.Upstream = "127.0.0.1:9010 }" },
	}
	for what, change := range bad {
		s := base
		change(&s)
		if err := checkService(s); !errors.Is(err, ErrBadInput) {
			t.Errorf("%s: want a refusal, got %v", what, err)
		}
	}
	if err := checkService(base); err != nil {
		t.Fatalf("the base app itself was refused: %v", err)
	}
}
