package main

import (
	"encoding/base64"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const authorizedKeyReceiver = "/usr/local/bin/btrfsBackup"

func generateAuthorizedKeyLine(restrictPath, publicKeyFile string) (string, error) {
	if !filepath.IsAbs(restrictPath) {
		return "", fmt.Errorf("restrict path must be absolute")
	}
	if strings.ContainsAny(restrictPath, "\r\n\x00") {
		return "", fmt.Errorf("restrict path cannot contain line breaks or NUL")
	}
	restrictPath = filepath.Clean(restrictPath)

	keyContents, err := os.ReadFile(publicKeyFile)
	if err != nil {
		return "", fmt.Errorf("read public key file %q: %w", publicKeyFile, err)
	}
	keyType, keyData, comment, err := parsePublicKeyLine(string(keyContents))
	if err != nil {
		return "", fmt.Errorf("parse public key file %q: %w", publicKeyFile, err)
	}

	command := authorizedKeyReceiver + " --receive --restrict " + shellQuote(restrictPath)
	authorizedKeysCommand := strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(command)
	line := fmt.Sprintf(`restrict,command="%s" %s %s`, authorizedKeysCommand, keyType, keyData)
	if comment != "" {
		line += " " + comment
	}
	return line, nil
}

func parsePublicKeyLine(contents string) (string, string, string, error) {
	line := strings.TrimSpace(contents)
	if line == "" || strings.ContainsAny(line, "\r\n") {
		return "", "", "", fmt.Errorf("expected exactly one public key line")
	}
	fields := strings.Fields(line)
	if len(fields) < 2 {
		return "", "", "", fmt.Errorf("expected key type and base64-encoded key data")
	}
	for _, char := range fields[0] {
		if !(char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' ||
			char >= '0' && char <= '9' || strings.ContainsRune("-_.+@", char)) {
			return "", "", "", fmt.Errorf("invalid public key type %q", fields[0])
		}
	}

	decoded, err := base64.StdEncoding.Strict().DecodeString(fields[1])
	if err != nil {
		return "", "", "", fmt.Errorf("decode public key data: %w", err)
	}
	if len(decoded) < 4 {
		return "", "", "", fmt.Errorf("public key data is too short")
	}
	keyTypeLength := binary.BigEndian.Uint32(decoded[:4])
	if keyTypeLength == 0 || uint64(keyTypeLength) > uint64(len(decoded)-4) {
		return "", "", "", fmt.Errorf("invalid public key type in key data")
	}
	if string(decoded[4:4+keyTypeLength]) != fields[0] {
		return "", "", "", fmt.Errorf("public key type does not match key data")
	}

	return fields[0], fields[1], strings.Join(fields[2:], " "), nil
}

func shellQuote(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\\''") + "'"
}
