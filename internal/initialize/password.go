package initialize

import (
	"fmt"
	"io"
)

const passwordLength = 32

const passwordAlphabet = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"

// generatePassword returns exactly 32 alphanumeric characters. Bytes that
// would bias the alphabet are rejected.
func generatePassword(reader io.Reader) (string, error) {
	if reader == nil {
		return "", fmt.Errorf("nil random reader")
	}
	limit := byte(256 - 256%len(passwordAlphabet))

	password := make([]byte, 0, passwordLength)
	buffer := make([]byte, 64)
	for len(password) < passwordLength {
		if _, err := io.ReadFull(reader, buffer); err != nil {
			return "", err
		}
		for _, value := range buffer {
			if value >= limit {
				continue
			}
			password = append(password, passwordAlphabet[int(value)%len(passwordAlphabet)])
			if len(password) == passwordLength {
				break
			}
		}
	}
	return string(password), nil
}
