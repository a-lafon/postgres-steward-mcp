package setup

import (
	"regexp"
	"strings"
	"testing"
)

func TestNewPassword(t *testing.T) {
	a, b := newPassword(), newPassword()
	if !regexp.MustCompile(`^[A-Z2-7]{26}$`).MatchString(a) || a == b {
		t.Errorf("newPassword() = %q then %q, want two different strings of 26 base32 characters", a, b)
	}
}

func TestScramVerifierSalt(t *testing.T) {
	salt := []byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15}
	// Computed with Python's hashlib.pbkdf2_hmac and hmac, not with this code.
	want := "SCRAM-SHA-256$4096:AAECAwQFBgcICQoLDA0ODw==$ivsv+koYh1WYIf3LUN76OJYYrVY3868qvAAiN2KLzp8=:Qd2tMtA2ukDydPiL5Tn0IRqjrQvsMcPCBYemI00P8JY="
	got, err := scramVerifierSalt("ABCDEFGHIJKLMNOPQRSTUVWXYZ", salt)
	if err != nil || got != want {
		t.Errorf("scramVerifierSalt() = %q, %v; want %q", got, err, want)
	}
}

func TestScramVerifierRandomSalt(t *testing.T) {
	a, err := scramVerifier("pw")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := scramVerifier("pw")
	salt := strings.SplitN(strings.TrimPrefix(a, "SCRAM-SHA-256$4096:"), "$", 2)[0]
	if a == b || len(salt) != 24 { // 16 bytes in base64
		t.Errorf("scramVerifier() = %q then %q, want two salts of 16 bytes", a, b)
	}
}

func TestScramVerifierRefuses(t *testing.T) {
	for _, pw := range []string{"", "café", "tab\there", "nul\x00", "del\x7f"} {
		if v, err := scramVerifierSalt(pw, make([]byte, 16)); err == nil {
			t.Errorf("scramVerifierSalt(%q) = %q, want an error", pw, v)
		}
	}
}
