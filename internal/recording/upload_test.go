package recording

import (
	"strings"
	"testing"
)

func TestNewUploadFrameCheckKeepsBackupCompatibility(t *testing.T) {
	frame := "\x04SYNTHETIC-NB"
	for body, valid := range map[string]bool{
		"": false, "SYNTHETIC": false, frame[:12]: false, frame: true,
		frame + "\x04": true, "\x60" + frame: true, frame + strings.Repeat("\x60", 40): false,
		"\x44abcde": true, "\x7c": true, "\xff": false,
	} {
		b := []byte(Header + body)
		if !ValidAudio(b) || ValidUpload(b) != valid {
			t.Fatalf("unexpected result for %q", body)
		}
	}
}
