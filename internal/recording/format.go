// Package recording defines the AMR-NB format accepted across upload and backup.
package recording

import (
	"bytes"
	"errors"
	"strings"
)

const Header = "#!AMR\n"
const MaxBytes = 2 << 20

var ErrInvalid = errors.New("invalid AMR-NB recording")

func ValidAudio(audio []byte) bool {
	return len(audio) <= MaxBytes && bytes.HasPrefix(audio, []byte(Header))
}

// ValidUpload requires mostly complete NB frames in new uploads. Follow
// the player's bounded recovery for reserved frame types. Later damage and a
// truncated tail remain recoverable. Old files keep their original backup rules.
func ValidUpload(audio []byte) bool {
	if !ValidAudio(audio) {
		return false
	}
	complete, damaged := 0, 0
	for pos := len(Header); pos < len(audio); {
		header := audio[pos]
		kind := (header >> 3) & 15
		size := frameSizes[kind]
		if size >= 0 && header&0x83 == 0 && pos+1+size <= len(audio) {
			complete++
		} else {
			damaged++
		}
		if size < 0 {
			size = 0
			if kind <= 11 {
				size = 5
			}
		}
		pos += 1 + size
	}
	// Allow one damaged frame even in short recordings, then one per ten good frames.
	return complete > 0 && damaged <= 1+complete/10
}

func ValidMediaID(id string) bool {
	if len(id) != 32 {
		return false
	}
	for _, c := range id {
		if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func ValidFileName(name string) bool {
	id, ok := strings.CutSuffix(name, ".amr")
	return ok && ValidMediaID(id)
}
