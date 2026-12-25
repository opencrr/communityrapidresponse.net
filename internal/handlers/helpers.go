package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"

	"github.com/go-playground/validator/v10"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/logging"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
)

// isSuperuserFromDB re-checks superuser status from the database.
// Use this instead of claims.IsSuperuser for authorization decisions
// to prevent privilege escalation via stale JWT claims.
func isSuperuserFromDB(ctx context.Context, userRepo *database.UserRepository, userID string) (bool, error) {
	user, err := userRepo.GetByID(ctx, userID)
	if err != nil {
		return false, err
	}
	return user.IsSuperuser, nil
}

// validate is the shared struct validator instance used by all handlers.
var validate = validator.New()

// validateStruct validates a struct using go-playground/validator tags.
// Returns a human-readable error message or empty string if valid.
func validateStruct(s interface{}) string {
	err := validate.Struct(s)
	if err == nil {
		return ""
	}

	var validationErrors validator.ValidationErrors
	if errors.As(err, &validationErrors) {
		var messages []string
		for _, fieldErr := range validationErrors {
			messages = append(messages, formatFieldError(fieldErr))
		}
		return strings.Join(messages, "; ")
	}

	return "Invalid request"
}

// isUsernameChar reports whether c is allowed in a username: ASCII letters,
// digits, or underscore.
func isUsernameChar(c rune) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_'
}

// isValidHTTPURL reports whether rawURL is a well-formed absolute http(s) URL.
// User-supplied resource/channel URLs are rendered into href attributes on the
// frontend, so non-http(s) schemes (notably javascript:) must be rejected at the
// source to prevent stored XSS.
func isValidHTTPURL(rawURL string) bool {
	if rawURL == "" || len(rawURL) > 2048 {
		return false
	}
	if hasWhitespaceOrControl(rawURL) {
		return false
	}
	if hasUnsafeChars(rawURL) {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return false
	}
	if u.String() != rawURL {
		return false
	}
	return true
}

// isValidSignalInviteLink reports whether rawURL is a valid Signal invite link.
// Must be https with host signal.group or signal.me, path "/" or empty, and a fragment (even if empty).
func isValidSignalInviteLink(rawURL string) bool {
	if rawURL == "" || len(rawURL) > 2048 {
		return false
	}
	if hasWhitespaceOrControl(rawURL) {
		return false
	}
	if hasUnsafeChars(rawURL) {
		return false
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	if u.Scheme != "https" {
		return false
	}
	host := strings.ToLower(u.Host)
	if host != "signal.group" && host != "signal.me" {
		return false
	}
	if u.User != nil {
		return false
	}
	if u.Port() != "" {
		return false
	}
	path := u.Path
	if path != "" && path != "/" {
		return false
	}
	// Check if fragment is present by looking for "#" in the original URL.
	// url.Parse's Fragment field works correctly for normal links; we just need
	// to distinguish between no fragment and empty fragment.
	if !strings.Contains(rawURL, "#") {
		return false
	}
	// url.String() may not preserve empty fragments (e.g., "https://signal.group/#" becomes
	// "https://signal.group/"), so we check if the parsed form matches the original
	// OR if the original has an empty fragment (ends with "#").
	expectedStr := u.String()
	if rawURL != expectedStr && !strings.HasSuffix(rawURL, "#") {
		return false
	}
	return true
}

// hasWhitespaceOrControl checks if string contains any whitespace or control characters.
func hasWhitespaceOrControl(s string) bool {
	for _, r := range s {
		if r <= 0x20 || r == 0x7F {
			return true
		}
	}
	return false
}

// hasUnsafeChars checks if string contains quote, angle bracket, backtick, or backslash.
func hasUnsafeChars(s string) bool {
	for _, r := range s {
		switch r {
		case '"', '\'', '<', '>', '`', '\\':
			return true
		}
	}
	return false
}

// formatFieldError converts a single field validation error into a readable message.
func formatFieldError(fe validator.FieldError) string {
	field := fe.Field()
	switch fe.Tag() {
	case "required":
		return fmt.Sprintf("%s is required", field)
	case "min":
		return fmt.Sprintf("%s must be at least %s", field, fe.Param())
	case "max":
		return fmt.Sprintf("%s must be at most %s", field, fe.Param())
	case "oneof":
		return fmt.Sprintf("%s must be one of: %s", field, fe.Param())
	case "email":
		return fmt.Sprintf("%s must be a valid email address", field)
	case "alphanum":
		return fmt.Sprintf("%s must contain only letters and numbers", field)
	default:
		return fmt.Sprintf("%s failed validation (%s)", field, fe.Tag())
	}
}

// errPasswordResetNotConfigured is a sentinel for the config-level case where
// password reset has no runtime error value available.
var errPasswordResetNotConfigured = errors.New("password reset not configured")

// uuidRegex matches standard UUID format (8-4-4-4-12 hex digits).
var uuidRegex = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)

// isValidUUID returns true if s is a valid UUID v4 format string.
func isValidUUID(s string) bool {
	return uuidRegex.MatchString(s)
}

// ErrorResponse represents an error response
type ErrorResponse struct {
	Error   string `json:"error"`
	Message string `json:"message"`
}

// ErrCodeSuperuserNoKey is returned (403) by the encrypted-secret serve endpoints
// when the caller is a current superuser. Superusers hold no wrapped DEKs, so
// this is distinct from key_pending (409) and never triggers a rekey prompt.
const ErrCodeSuperuserNoKey = "superuser_no_key"

// writeJSON writes a JSON response
func writeJSON(w http.ResponseWriter, status int, data interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

// writeError writes an error response
func writeError(w http.ResponseWriter, status int, errorCode, message string) {
	writeJSON(w, status, ErrorResponse{
		Error:   errorCode,
		Message: message,
	})
}

// writeServerError logs the error and writes a 500 response.
// For context-canceled/deadline-exceeded requests where the client is gone,
// logs at INFO level and skips Sentry. Otherwise logs at ERROR level and captures to Sentry.
func writeServerError(w http.ResponseWriter, r *http.Request, err error, message, component, operation string) {
	requestID := logging.RequestID(r.Context())
	isClientGone := r.Context().Err() != nil
	isClientCanceled := errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)

	if isClientCanceled && isClientGone {
		slog.InfoContext(r.Context(), "client_disconnected",
			"component", component,
			"operation", operation,
			"error", err.Error())
	} else {
		slog.ErrorContext(r.Context(), "server error",
			"request_id", requestID,
			"component", component,
			"operation", operation,
			"error", err.Error())
		_ = appSentry.CaptureErrorWithContext(r.Context(), err, "component", component, "operation", operation)
	}
	writeError(w, http.StatusInternalServerError, "internal_error", message)
}

// logAuditError captures a non-nil audit log error in Sentry.
func logAuditError(r *http.Request, err error, action string) {
	if err != nil {
		_ = appSentry.CaptureErrorWithContext(r.Context(), err, "component", "audit", "operation", action)
	}
}

// getPathParam extracts a path parameter from the URL
// This is a simple implementation - in production, use a router like chi
func getPathParam(r *http.Request, name string) string {
	if value := r.URL.Query().Get(name); value != "" {
		return value
	}

	path := r.URL.Path
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	if len(parts) == 0 {
		return ""
	}

	switch {
	case strings.HasPrefix(path, "/api/v1/groups/") && name == "id":
		if len(parts) > 3 {
			return parts[3]
		}
	case strings.HasPrefix(path, "/api/v1/groups/") && name == "user_id":
		if len(parts) > 4 && parts[3] == "blocked-users" {
			return parts[4]
		}
		if len(parts) > 4 && parts[3] == "trust-vouches" {
			return parts[4]
		}
	case strings.HasPrefix(path, "/api/v1/groups/") && name == "rid":
		if len(parts) > 4 && parts[3] == "resources" {
			return parts[4]
		}
	case strings.HasPrefix(path, "/api/v1/communities/") && name == "id":
		if len(parts) > 3 {
			return parts[3]
		}
	case strings.HasPrefix(path, "/api/v1/schools/") && name == "id":
		if len(parts) > 3 {
			return parts[3]
		}
	case strings.HasPrefix(path, "/api/v1/school-districts/") && name == "id":
		if len(parts) > 3 {
			return parts[3]
		}
	}
	return ""
}

// NotificationServiceInterface defines the interface for notification operations
// Used by handlers to queue notifications without depending on the concrete implementation
type NotificationServiceInterface interface {
	// QueueInviteLinkUpdatedEvent queues a fan-out notification for invite link updates
	QueueInviteLinkUpdatedEvent(ctx context.Context, groupID, regionID string) error

	// QueueVerificationComplete queues a notification for postcard verification completion
	QueueVerificationComplete(ctx context.Context, userID, regionID string) error

	// QueueVouchReceived queues a notification when a user receives a vouch
	QueueVouchReceived(ctx context.Context, userID, voucherID, regionID string) error

	// QueueVouchComplete queues a notification when a user achieves vouch verification
	QueueVouchComplete(ctx context.Context, userID, regionID string) error

	// QueueRekeyingNeededEvent queues a fan-out notification for key rotation rekey
	QueueRekeyingNeededEvent(ctx context.Context, userID string) error
}
