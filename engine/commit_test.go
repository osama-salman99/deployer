package engine

import "testing"

func TestNoteDropsTrailersAndJoinsWrappedLines(t *testing.T) {
	n := noteOf("Releases no longer go missing\r\n\r\nDeploy only recorded\r\nthe newest build.\r\n\r\nNow older ones too.\r\n\r\nCo-Authored-By: Someone <x@y>\r\nClaude-Session: https://example.com/s")
	if n.Title != "Releases no longer go missing" || n.Body != "Deploy only recorded the newest build.\n\nNow older ones too." {
		t.Errorf("note = %#v", n)
	}
}
