package services

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"

	"golang.org/x/crypto/hkdf"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
)

var (
	ErrAliasedEmailNotAllowed  = errors.New("email aliases with '+' are not allowed")
	ErrUnsupportedEmailBackend = errors.New("unsupported email backend")
)

// RedactEmail masks the local part of an email address for safe logging,
// e.g. "jdoe@example.com" becomes "j***@example.com".
func RedactEmail(email string) string {
	parts := strings.SplitN(email, "@", 2)
	if len(parts) != 2 {
		return "***"
	}
	local := parts[0]
	if len(local) <= 1 {
		return local + "***@" + parts[1]
	}
	return string(local[0]) + "***@" + parts[1]
}

// NewEmailService creates an email service based on the configuration.
// It returns the appropriate backend implementation based on cfg.Backend.
//
// Supported backends:
//   - "mock": Logs emails instead of sending (for development)
//   - "sendgrid": Uses SendGrid API
//   - "smtp": Uses standard SMTP
func NewEmailService(cfg *config.EmailConfig) (EmailServiceInterface, error) {
	switch cfg.Backend {
	case config.EmailBackendMock, "":
		// Default to mock if not specified
		return NewMockEmailService(cfg), nil
	case config.EmailBackendSendGrid:
		if cfg.SendGridAPIKey == "" {
			return nil, fmt.Errorf("SendGrid API key is required when using sendgrid backend")
		}
		return NewSendGridEmailService(cfg), nil
	case config.EmailBackendSMTP:
		if cfg.SMTPHost == "" {
			return nil, fmt.Errorf("SMTP host is required when using smtp backend")
		}
		return NewSMTPEmailService(cfg), nil
	default:
		return nil, fmt.Errorf("%w: %s", ErrUnsupportedEmailBackend, cfg.Backend)
	}
}

const blockedEmailKeyInfo = "crr-blocked-email-v1"

// DeriveBlockedEmailKey derives the HMAC key used to fingerprint the emails of
// soft-deleted (blocked) accounts. It uses HKDF-SHA256 over the MFA encryption
// key, falling back to the JWT secret when that key is empty (dev with MFA off).
func DeriveBlockedEmailKey(mfaEncryptionKey, jwtSecret string) []byte {
	source := mfaEncryptionKey
	if source == "" {
		source = jwtSecret
	}
	key := make([]byte, 32)
	// HKDF with SHA-256 cannot fail for a 32-byte output.
	_, _ = io.ReadFull(hkdf.New(sha256.New, []byte(source), nil, []byte(blockedEmailKeyInfo)), key)
	return key
}

// BlockedEmailFingerprint returns "hmac:" followed by the lowercase hex
// HMAC-SHA256 of an already-normalized email, keyed with the output of
// DeriveBlockedEmailKey. It replaces the real email on soft-deleted users so
// re-registration with a blocked address can still be detected.
//
// Rotating the source key (MFA_ENCRYPTION_KEY, or the JWT secret when that is
// empty) leaves existing fingerprints unmatched, so blocked addresses would be
// able to register again.
func BlockedEmailFingerprint(key []byte, normalizedEmail string) string {
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(normalizedEmail))
	return "hmac:" + hex.EncodeToString(mac.Sum(nil))
}

// NormalizedEmailOrFallback returns the stored normalized email when present,
// otherwise normalizes email, falling back to a trimmed lowercase form if
// normalization fails. Used to derive the email fingerprint for deleted users.
func NormalizedEmailOrFallback(email string, stored *string) string {
	if stored != nil && *stored != "" {
		return *stored
	}
	if n, err := NormalizeEmail(email); err == nil {
		return n
	}
	return strings.ToLower(strings.TrimSpace(email))
}

// NormalizeEmail normalizes an email address for duplicate detection.
// It rejects '+' aliases, normalizes googlemail.com to gmail.com,
// and removes dots from Gmail local parts.
// Returns the normalized email in lowercase.
func NormalizeEmail(email string) (string, error) {
	email = strings.TrimSpace(email)
	if email == "" {
		return "", errors.New("email is required")
	}

	// Check for '+' alias (reject outright)
	if strings.Contains(email, "+") {
		return "", ErrAliasedEmailNotAllowed
	}

	// Split into local and domain parts
	parts := strings.Split(email, "@")
	if len(parts) != 2 {
		return "", errors.New("invalid email format")
	}

	localPart := parts[0]
	domain := strings.ToLower(parts[1])

	// Validate local part and domain are not empty
	if localPart == "" || domain == "" {
		return "", errors.New("invalid email format")
	}

	// Normalize googlemail.com to gmail.com
	if domain == "googlemail.com" {
		domain = "gmail.com"
	}

	// For Gmail addresses, remove dots from the local part
	if domain == "gmail.com" {
		localPart = strings.ReplaceAll(localPart, ".", "")
	}

	// Return lowercase normalized email
	return strings.ToLower(localPart) + "@" + domain, nil
}

// ContainsEmailAlias checks if an email contains a '+' alias character.
// This is a lightweight check used during validation before full normalization.
func ContainsEmailAlias(email string) bool {
	return strings.Contains(email, "+")
}
