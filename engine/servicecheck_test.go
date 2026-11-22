package engine

import (
	"errors"
	"testing"
)

// The apps as they are set up today must all still pass.
func TestCheckServiceKeepsTodaysApps(t *testing.T) {
	ok := []Service{
		{Name: "transport-service", Repo: "osama-salman99/transport-service", Unit: "transport-service@.service", Kind: KindJar,
			Target: "/opt/transport-service/app.jar", AssetPattern: `\.jar$`, HealthURL: "http://localhost:8141/actuator/health",
			PublicURL: "https://transport.example.test", Slots: true, Upstream: "127.0.0.1:8140"},
		{Name: "osmosis-index", Repo: "osama-salman99/osmosis-index", Kind: KindTarball, Target: "/var/www/osmosis",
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
	base := Service{Name: "cart", Repo: "osama-salman99/cart", Unit: "cart@.service", Kind: KindJar,
		Target: "/opt/cart/app.jar", AssetPattern: `\.jar$`, HealthURL: "http://localhost:8281/actuator/health",
		PublicURL: "https://cart.example.test", Slots: true, Upstream: "127.0.0.1:8280"}
	bad := map[string]func(*Service){
		"newline in name":     func(s *Service) { s.Name = "cart\n}\nimport /etc/x" },
		"brace in name":       func(s *Service) { s.Name = "cart{" },
		"dots name":           func(s *Service) { s.Name = ".." },
		"capital name":        func(s *Service) { s.Name = "Cart" },
		"repo extra slash":    func(s *Service) { s.Repo = "osama-salman99/cart/x" },
		"repo newline":        func(s *Service) { s.Repo = "osama-salman99/cart\n" },
		"unit option":         func(s *Service) { s.Unit = "--now" },
		"unit no suffix":      func(s *Service) { s.Unit = "cart" },
		"target dotdot":       func(s *Service) { s.Target = "/opt/cart/../../etc/passwd" },
		"target newline":      func(s *Service) { s.Target = "/opt/cart/app.jar\n" },
		"health not web":      func(s *Service) { s.HealthURL = "file:///etc/passwd" },
		"public with newline": func(s *Service) { s.PublicURL = "https://cart.example.test\n}" },
		"upstream elsewhere":  func(s *Service) { s.Upstream = "10.0.0.5:8280" },
		"upstream brace":      func(s *Service) { s.Upstream = "127.0.0.1:8280 }" },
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
