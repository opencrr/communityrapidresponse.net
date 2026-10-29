package services

import (
	"strings"
	"testing"
)

func TestNormalizeEmail_RejectsPlus(t *testing.T) {
	testCases := []struct {
		email string
	}{
		{"user+test@example.com"},
		{"john+alias@example.com"},
		{"test+123@example.com"},
	}

	for _, tc := range testCases {
		_, err := NormalizeEmail(tc.email)
		if err != ErrAliasedEmailNotAllowed {
			t.Errorf("NormalizeEmail(%q) expected ErrAliasedEmailNotAllowed, got %v", tc.email, err)
		}
	}
}

func TestNormalizeEmail_NormalizesGmailDots(t *testing.T) {
	testCases := []struct {
		input    string
		expected string
	}{
		{"j.o.h.n@gmail.com", "john@gmail.com"},
		{"john.doe@gmail.com", "johndoe@gmail.com"},
		{"J.D.O.E@Gmail.com", "jdoe@gmail.com"},
		{"a.b.c.d@GMAIL.COM", "abcd@gmail.com"},
		{"test..user@gmail.com", "testuser@gmail.com"},
	}

	for _, tc := range testCases {
		result, err := NormalizeEmail(tc.input)
		if err != nil {
			t.Errorf("NormalizeEmail(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if result != tc.expected {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", tc.input, result, tc.expected)
		}
	}
}

func TestNormalizeEmail_NormalizesGooglemail(t *testing.T) {
	testCases := []struct {
		input    string
		expected string
	}{
		{"user@googlemail.com", "user@gmail.com"},
		{"j.o.h.n@googlemail.com", "john@gmail.com"},
		{"User@GoogleMail.com", "user@gmail.com"},
		{"Test.User@GOOGLEMAIL.COM", "testuser@gmail.com"},
	}

	for _, tc := range testCases {
		result, err := NormalizeEmail(tc.input)
		if err != nil {
			t.Errorf("NormalizeEmail(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if result != tc.expected {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", tc.input, result, tc.expected)
		}
	}
}

func TestNormalizeEmail_PreservesDotsForOtherDomains(t *testing.T) {
	testCases := []struct {
		input    string
		expected string
	}{
		{"j.doe@example.com", "j.doe@example.com"},
		{"john.smith@example.org", "john.smith@example.org"},
		{"user.name@example.net", "user.name@example.net"},
		{"J.Doe@example.com", "j.doe@example.com"},
	}

	for _, tc := range testCases {
		result, err := NormalizeEmail(tc.input)
		if err != nil {
			t.Errorf("NormalizeEmail(%q) unexpected error: %v", tc.input, err)
			continue
		}
		if result != tc.expected {
			t.Errorf("NormalizeEmail(%q) = %q, want %q", tc.input, result, tc.expected)
		}
	}
}

func TestNormalizeEmail_InvalidEmails(t *testing.T) {
	testCases := []struct {
		email string
	}{
		{""},
		{"invalid"},
		{"no-at-sign.com"},
		{"@nodomain.com"},
		{"two@@ats.com"},
	}

	for _, tc := range testCases {
		_, err := NormalizeEmail(tc.email)
		if err == nil {
			t.Errorf("NormalizeEmail(%q) expected error, got nil", tc.email)
		}
	}
}

func TestContainsEmailAlias(t *testing.T) {
	testCases := []struct {
		email    string
		expected bool
	}{
		{"user+test@example.com", true},
		{"user@example.com", false},
		{"john+@example.com", true},
		{"+test@example.com", true},
		{"noplussign@example.com", false},
	}

	for _, tc := range testCases {
		result := ContainsEmailAlias(tc.email)
		if result != tc.expected {
			t.Errorf("ContainsEmailAlias(%q) = %v, want %v", tc.email, result, tc.expected)
		}
	}
}

func TestBlockedEmailFingerprint(t *testing.T) {
	keyA := DeriveBlockedEmailKey("01234567890123456789012345678901", "jwt")
	keyB := DeriveBlockedEmailKey("abcdefghijklmnopqrstuvwxyz012345", "jwt")
	const email = "someone@example.com"

	fp := BlockedEmailFingerprint(keyA, email)
	if !strings.HasPrefix(fp, "hmac:") {
		t.Errorf("fingerprint %q lacks hmac: prefix", fp)
	}
	if strings.Contains(fp, "someone") || strings.Contains(fp, "example") {
		t.Errorf("fingerprint %q leaks the email", fp)
	}
	if fp != BlockedEmailFingerprint(keyA, email) {
		t.Error("fingerprint is not deterministic")
	}
	if fp == BlockedEmailFingerprint(keyB, email) {
		t.Error("fingerprint did not change with a different key")
	}
	if fp == BlockedEmailFingerprint(keyA, "other@example.com") {
		t.Error("fingerprint did not change with a different email")
	}
	// Empty MFA key falls back to the JWT secret.
	if string(DeriveBlockedEmailKey("", "jwt")) == string(DeriveBlockedEmailKey("", "other")) {
		t.Error("fallback key did not depend on the JWT secret")
	}
}
