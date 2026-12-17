package requestid

import (
	"crypto/rand"
	"encoding/hex"
)

const Header = "X-Request-ID"

const maxLength = 128

func Valid(id string) bool {
	if len(id) == 0 || len(id) > maxLength {
		return false
	}

	for _, char := range id {
		if !((char >= 'a' && char <= 'z') ||
			(char >= 'A' && char <= 'Z') ||
			(char >= '0' && char <= '9') ||
			char == '-' || char == '_' || char == '.' || char == ':') {
			return false
		}
	}

	return true
}

func New() (string, error) {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return "", err
	}

	id[6] = (id[6] & 0x0f) | 0x40
	id[8] = (id[8] & 0x3f) | 0x80

	return hex.EncodeToString(id[:]), nil
}
