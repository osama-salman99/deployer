// Package site is the one place the site's domain is read: the BASE_DOMAIN setting,
// e.g. example.org. Deploy is deploy.<domain>, the sign-in auth.<domain>, and the
// shared page scripts come from the domain itself.
package site

import "os"

// Domain is the site's domain, or "" when it is not set.
func Domain() string { return os.Getenv("BASE_DOMAIN") }

// URL is https://<sub>.<domain><path>, or https://<domain><path> when sub is "".
func URL(sub, path string) string {
	h := Domain()
	if sub != "" {
		h = sub + "." + h
	}
	return "https://" + h + path
}
