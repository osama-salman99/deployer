package engine

import "os"

// The tests run on a made-up site.
func init() { os.Setenv("BASE_DOMAIN", "example.test") }
