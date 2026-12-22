package main

import (
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateAuthorizedKeyLineQuotesRestrictedPath(t *testing.T) {
	publicKeyFile := filepath.Join(t.TempDir(), "backup.pub")
	keyData := encodedTestPublicKey("ssh-ed25519")
	if err := os.WriteFile(publicKeyFile, []byte("ssh-ed25519 "+keyData+" backup@host\n"), 0600); err != nil {
		t.Fatal(err)
	}

	line, err := generateAuthorizedKeyLine("/backup root/o'$HOME", publicKeyFile)
	if err != nil {
		t.Fatal(err)
	}

	want := `restrict,command="/usr/local/bin/btrfsBackup --receive --restrict '/backup root/o'\\''$HOME'" ssh-ed25519 ` + keyData + " backup@host"
	if line != want {
		t.Fatalf("generated line:\n got: %s\nwant: %s", line, want)
	}

	line, err = generateAuthorizedKeyLine(`/backup "quoted"\folder`, publicKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	want = `restrict,command="/usr/local/bin/btrfsBackup --receive --restrict '/backup \"quoted\"\\folder'" ssh-ed25519 ` + keyData + " backup@host"
	if line != want {
		t.Fatalf("generated line with quotes and backslash:\n got: %s\nwant: %s", line, want)
	}
}

func TestGenerateAuthorizedKeyLineRejectsInvalidInputs(t *testing.T) {
	publicKeyFile := filepath.Join(t.TempDir(), "invalid.pub")
	if err := os.WriteFile(publicKeyFile, []byte("ssh-ed25519 "+encodedTestPublicKey("ssh-rsa")), 0600); err != nil {
		t.Fatal(err)
	}

	if _, err := generateAuthorizedKeyLine("/backup", publicKeyFile); err == nil {
		t.Fatal("expected mismatched public key type to fail")
	}
	if _, err := generateAuthorizedKeyLine("relative/path", publicKeyFile); err == nil {
		t.Fatal("expected relative restriction path to fail")
	}
}

func TestParsePublicKeyLineRejectsMultipleKeys(t *testing.T) {
	line := "ssh-ed25519 " + encodedTestPublicKey("ssh-ed25519") + "\nssh-ed25519 " + encodedTestPublicKey("ssh-ed25519")
	if _, _, _, err := parsePublicKeyLine(line); err == nil {
		t.Fatal("expected multiple public key lines to fail")
	}
}

func encodedTestPublicKey(keyType string) string {
	data := binary.BigEndian.AppendUint32(nil, uint32(len(keyType)))
	data = append(data, keyType...)
	data = binary.BigEndian.AppendUint32(data, 32)
	data = append(data, make([]byte, 32)...)
	return base64.StdEncoding.EncodeToString(data)
}

func TestParsePublicKeyLinePreservesComment(t *testing.T) {
	keyData := encodedTestPublicKey("ssh-ed25519")
	keyType, gotData, comment, err := parsePublicKeyLine("ssh-ed25519 " + keyData + " backup key")
	if err != nil {
		t.Fatal(err)
	}
	if keyType != "ssh-ed25519" || gotData != keyData || comment != "backup key" {
		t.Fatalf("parsed public key = (%q, %q, %q)", keyType, gotData, comment)
	}
}
