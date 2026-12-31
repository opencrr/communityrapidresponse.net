package handlers

import (
	"context"
	"crypto/rsa"
	"crypto/x509"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"golang.org/x/crypto/bcrypt"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// EncryptionHandler handles encryption key management endpoints
type EncryptionHandler struct {
	db                  *database.DB
	encryptionKeyRepo   *database.EncryptionKeyRepository
	encryptedSecretRepo *database.EncryptedSecretRepository
	regionRepo          *database.RegionRepository
	schoolRepo          *database.SchoolRepository
	userRepo            *database.UserRepository
	groupRepo           *database.GroupRepository
	signalGroupRepo     *database.SignalGroupRepository
	connectionRepo      *database.ConnectionRepository
	auditRepo           *database.AuditRepository
	notificationService NotificationServiceInterface
	passwordChecker     *PasswordChecker
}

// NewEncryptionHandler creates a new encryption handler
func NewEncryptionHandler(
	db *database.DB,
	encryptionKeyRepo *database.EncryptionKeyRepository,
	encryptedSecretRepo *database.EncryptedSecretRepository,
	regionRepo *database.RegionRepository,
	schoolRepo *database.SchoolRepository,
	userRepo *database.UserRepository,
	groupRepo *database.GroupRepository,
	signalGroupRepo *database.SignalGroupRepository,
	connectionRepo *database.ConnectionRepository,
	auditRepo *database.AuditRepository,
) *EncryptionHandler {
	return &EncryptionHandler{
		db:                  db,
		encryptionKeyRepo:   encryptionKeyRepo,
		encryptedSecretRepo: encryptedSecretRepo,
		regionRepo:          regionRepo,
		schoolRepo:          schoolRepo,
		userRepo:            userRepo,
		groupRepo:           groupRepo,
		signalGroupRepo:     signalGroupRepo,
		connectionRepo:      connectionRepo,
		auditRepo:           auditRepo,
	}
}

// SetPasswordChecker sets the checker used for the password on key writes.
func (h *EncryptionHandler) SetPasswordChecker(c *PasswordChecker) {
	h.passwordChecker = c
}

// HasPasswordChecker reports whether a password checker is set.
func (h *EncryptionHandler) HasPasswordChecker() bool {
	return h.passwordChecker != nil
}

// checkKeyWritePassword runs the password check before a key-write transaction. Without a checker
// it does nothing and the password is compared under the row lock. It returns false after writing
// the response.
func (h *EncryptionHandler) checkKeyWritePassword(w http.ResponseWriter, r *http.Request, claims *middleware.Claims, password string) (VerifiedPassword, bool) {
	if h.passwordChecker == nil {
		return VerifiedPassword{}, true
	}
	verified, err := h.passwordChecker.Check(r.Context(), claims.UserID, password)
	if err == nil {
		return verified, true
	}
	if errors.Is(err, ErrPasswordRequired) {
		err = ErrPasswordIncorrect
	}
	if !writePasswordCheckError(w, err, errKeyInvalidPassword.status, errKeyInvalidPassword.message) {
		writeServerError(w, r, err, "Failed to check password", "encryption", "check_password")
	}
	return VerifiedPassword{}, false
}

// SetNotificationService sets the notification service
func (h *EncryptionHandler) SetNotificationService(svc NotificationServiceInterface) {
	h.notificationService = svc
}

// validatePublicKey validates that a public key is a valid RSA-2048 key in PKIX/SPKI format with exponent 65537
func validatePublicKey(publicKeyStr string) error {
	decoded, err := base64.StdEncoding.DecodeString(publicKeyStr)
	if err != nil {
		return errors.New("invalid_public_key: malformed base64")
	}

	pubKey, err := x509.ParsePKIXPublicKey(decoded)
	if err != nil {
		return errors.New("invalid_public_key: not valid PKIX/SPKI format")
	}

	rsaKey, ok := pubKey.(*rsa.PublicKey)
	if !ok {
		return errors.New("invalid_public_key: not an RSA key")
	}

	if rsaKey.N.BitLen() != 2048 {
		return errors.New("invalid_public_key: RSA key must be 2048 bits")
	}

	if rsaKey.E != 65537 {
		return errors.New("invalid_public_key: RSA exponent must be 65537")
	}

	return nil
}

// validateWrappedDEK validates that a wrapped DEK base64-decodes to exactly 256 bytes (RSA-2048 modulus)
func validateWrappedDEK(wrappedDEK string) error {
	decoded, err := base64.StdEncoding.DecodeString(wrappedDEK)
	if err != nil {
		return errors.New("invalid_wrapped_key: malformed base64")
	}
	if len(decoded) != 256 {
		return errors.New("invalid_wrapped_key: wrapped key must be exactly 256 bytes")
	}
	return nil
}

// expectedUserHeader lets a client bind a request to the account it was prepared for.
const expectedUserHeader = "X-Expected-User-ID"

// checkExpectedUser rejects a request prepared for a different account than the authenticated one
// (409 account_changed). It returns false after writing the response.
func checkExpectedUser(w http.ResponseWriter, r *http.Request, claims *middleware.Claims) bool {
	expected := r.Header.Get(expectedUserHeader)
	if expected != "" && expected != claims.UserID {
		writeError(w, http.StatusConflict, "account_changed", "You are signed in as a different account than this request was prepared for")
		return false
	}
	return true
}

// keyWriteError is returned from a key-write transaction to roll it back with a specific response.
type keyWriteError struct {
	status  int
	code    string
	message string
}

func (e *keyWriteError) Error() string { return e.code + ": " + e.message }

var (
	errKeyInvalidPassword = &keyWriteError{http.StatusForbidden, "invalid_password", "Current password is incorrect"}
	errKeyBackupChanged   = &keyWriteError{http.StatusConflict, "key_backup_changed", "Your encryption backup changed. Reload and try again."}
	errKeysExist          = &keyWriteError{http.StatusConflict, "keys_exist", "Encryption keys already exist for this account"}
	errTokenRevoked       = &keyWriteError{http.StatusUnauthorized, "token_revoked", "Your session has been invalidated. Please log in again."}
)

// writeKeyWriteError writes err as a keyWriteError response and reports whether it was one.
func writeKeyWriteError(w http.ResponseWriter, err error) bool {
	var kwe *keyWriteError
	if errors.As(err, &kwe) {
		writeError(w, kwe.status, kwe.code, kwe.message)
		return true
	}
	return false
}

// lockUserForKeyWrite locks the caller's user row, then confirms the password. With a checker it
// confirms the earlier check (token and password hash unchanged); without one it rejects a token
// that token_invalidated_at has invalidated (same comparison as the auth middleware) and compares
// password against the locked hash.
func (h *EncryptionHandler) lockUserForKeyWrite(ctx context.Context, tx *sql.Tx, claims *middleware.Claims, password string, verified VerifiedPassword) error {
	locked, err := h.userRepo.LockForUpdateTx(ctx, tx, claims.UserID)
	if errors.Is(err, database.ErrUserNotFound) {
		return errTokenRevoked
	}
	if err != nil {
		return err
	}
	if h.passwordChecker != nil {
		if err := verified.ConfirmTx(claims, locked); err != nil {
			if errors.Is(err, ErrPasswordIncorrect) {
				return errKeyInvalidPassword
			}
			return err
		}
		return nil
	}
	if locked.TokenInvalidatedAt != nil && claims.IssuedAt != nil && !claims.IssuedAt.After(*locked.TokenInvalidatedAt) {
		return errTokenRevoked
	}
	if password == "" || bcrypt.CompareHashAndPassword([]byte(locked.PasswordHash), []byte(password)) != nil {
		return errKeyInvalidPassword
	}
	return nil
}

// UploadKeys handles POST /api/v1/encryption/keys — upload public key + wrapped backup
func (h *EncryptionHandler) UploadKeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}
	if !checkExpectedUser(w, r, claims) {
		return
	}

	var req models.CreateEncryptionKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	if validationMsg := validateStruct(&req); validationMsg != "" {
		writeError(w, http.StatusBadRequest, "validation_error", validationMsg)
		return
	}

	if req.PublicKey == "" || req.WrappedPrivateKey == "" || req.KeySalt == "" || req.KeyIV == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "All encryption key fields are required")
		return
	}

	if err := validatePublicKey(req.PublicKey); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_public_key", err.Error())
		return
	}

	key := &models.UserEncryptionKey{
		UserID:            claims.UserID,
		PublicKey:         req.PublicKey,
		WrappedPrivateKey: req.WrappedPrivateKey,
		KeySalt:           req.KeySalt,
		KeyIV:             req.KeyIV,
	}

	verified, ok := h.checkKeyWritePassword(w, r, claims, req.CurrentPassword)
	if !ok {
		return
	}

	// Group memberships are read outside the transaction; they only drive placeholder rows.
	userGroups, err := h.groupRepo.GetUserGroups(r.Context(), claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to get user groups", "encryption", "upload_keys")
		return
	}

	// Create only: the insert never overwrites, so a concurrent or repeated first upload gets 409.
	if err := h.db.Transaction(r.Context(), func(tx *sql.Tx) error {
		if err := h.lockUserForKeyWrite(r.Context(), tx, claims, req.CurrentPassword, verified); err != nil {
			return err
		}
		if err := h.encryptionKeyRepo.CreateTx(r.Context(), tx, key); err != nil {
			if errors.Is(err, database.ErrEncryptionKeyExists) {
				return errKeysExist
			}
			return err
		}
		for _, group := range userGroups {
			if err := h.encryptedSecretRepo.InsertMembershipPlaceholders(r.Context(), tx, claims.UserID, group.ID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		if writeKeyWriteError(w, err) {
			return
		}
		writeServerError(w, r, err, "Failed to store keys and create placeholders", "encryption", "upload_keys")
		return
	}

	writeJSON(w, http.StatusCreated, map[string]interface{}{
		"stored": true,
	})
}

// GetKeys handles GET /api/v1/encryption/keys — get own wrapped backup
func (h *EncryptionHandler) GetKeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	if !checkExpectedUser(w, r, claims) {
		return
	}

	key, err := h.encryptionKeyRepo.GetByUserID(r.Context(), claims.UserID)
	if errors.Is(err, database.ErrEncryptionKeyNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "No encryption keys found")
		return
	}
	if err != nil {
		writeServerError(w, r, err, "Failed to get encryption keys", "encryption", "get_keys")
		return
	}

	writeJSON(w, http.StatusOK, models.EncryptionKeyResponse{
		PublicKey:         key.PublicKey,
		WrappedPrivateKey: key.WrappedPrivateKey,
		KeySalt:           key.KeySalt,
		KeyIV:             key.KeyIV,
		RotatedAt:         key.RotatedAt,
	})
}

// UpdateKeys handles PUT /api/v1/encryption/keys — re-wrap private key (password change)
func (h *EncryptionHandler) UpdateKeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}
	if !checkExpectedUser(w, r, claims) {
		return
	}

	var req models.UpdateEncryptionKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	if validationMsg := validateStruct(&req); validationMsg != "" {
		writeError(w, http.StatusBadRequest, "validation_error", validationMsg)
		return
	}

	if req.WrappedPrivateKey == "" || req.KeySalt == "" || req.KeyIV == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "All encryption key fields are required")
		return
	}

	verified, ok := h.checkKeyWritePassword(w, r, claims, req.CurrentPassword)
	if !ok {
		return
	}

	if err := h.db.Transaction(r.Context(), func(tx *sql.Tx) error {
		if err := h.lockUserForKeyWrite(r.Context(), tx, claims, req.CurrentPassword, verified); err != nil {
			return err
		}
		stored, err := h.encryptionKeyRepo.GetByUserIDForUpdateTx(r.Context(), tx, claims.UserID)
		if err != nil {
			return err
		}
		if req.PreviousWrappedPrivateKey == "" || req.PreviousWrappedPrivateKey != stored.WrappedPrivateKey {
			return errKeyBackupChanged
		}
		return h.encryptionKeyRepo.UpdateBackupTx(r.Context(), tx, claims.UserID, req.WrappedPrivateKey, req.KeySalt, req.KeyIV)
	}); err != nil {
		if errors.Is(err, database.ErrEncryptionKeyNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "No encryption keys found to update")
			return
		}
		if writeKeyWriteError(w, err) {
			return
		}
		writeServerError(w, r, err, "Failed to update encryption keys", "encryption", "update_keys")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"updated": true,
	})
}

// RotateKeys handles POST /api/v1/encryption/keys/rotate — upload new keypair (password reset)
func (h *EncryptionHandler) RotateKeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}
	if !checkExpectedUser(w, r, claims) {
		return
	}

	var req models.RotateEncryptionKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	if validationMsg := validateStruct(&req); validationMsg != "" {
		writeError(w, http.StatusBadRequest, "validation_error", validationMsg)
		return
	}

	if req.PublicKey == "" || req.WrappedPrivateKey == "" || req.KeySalt == "" || req.KeyIV == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "All encryption key fields are required")
		return
	}

	if err := validatePublicKey(req.PublicKey); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_public_key", err.Error())
		return
	}

	key := &models.UserEncryptionKey{
		UserID:            claims.UserID,
		PublicKey:         req.PublicKey,
		WrappedPrivateKey: req.WrappedPrivateKey,
		KeySalt:           req.KeySalt,
		KeyIV:             req.KeyIV,
	}

	verified, ok := h.checkKeyWritePassword(w, r, claims, req.CurrentPassword)
	if !ok {
		return
	}

	if err := h.db.Transaction(r.Context(), func(tx *sql.Tx) error {
		if err := h.lockUserForKeyWrite(r.Context(), tx, claims, req.CurrentPassword, verified); err != nil {
			return err
		}
		stored, err := h.encryptionKeyRepo.GetByUserIDForUpdateTx(r.Context(), tx, claims.UserID)
		if errors.Is(err, database.ErrEncryptionKeyNotFound) {
			return errKeyBackupChanged
		}
		if err != nil {
			return err
		}
		if req.PreviousPublicKey == "" || req.PreviousWrappedPrivateKey == "" ||
			req.PreviousPublicKey != stored.PublicKey || req.PreviousWrappedPrivateKey != stored.WrappedPrivateKey {
			return errKeyBackupChanged
		}
		if err := h.encryptionKeyRepo.ReplaceKeysTx(r.Context(), tx, key); err != nil {
			return err
		}
		// Flag all existing wrapped DEKs for this user as needing re-key. A failure here rolls the
		// rotation back, so a replaced public key never exists without its rows flagged.
		if h.encryptedSecretRepo != nil {
			if err := h.encryptedSecretRepo.FlagRekeyForUserTx(r.Context(), tx, claims.UserID); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		if writeKeyWriteError(w, err) {
			return
		}
		writeServerError(w, r, err, "Failed to rotate encryption keys", "encryption", "rotate_keys")
		return
	}

	if h.encryptedSecretRepo != nil && h.notificationService != nil {
		if err := h.notificationService.QueueRekeyingNeededEvent(r.Context(), claims.UserID); err != nil {
			slog.ErrorContext(r.Context(), "failed to queue rekey notification", "user_id", claims.UserID, "error", err)
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rotated": true,
	})
}

// GetPublicKeys handles GET /api/v1/encryption/public-keys?region_id=X (or school_id, district_id, group_id, connection_id, owner_group_id)
func (h *EncryptionHandler) GetPublicKeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	regionID := r.URL.Query().Get("region_id")
	schoolID := r.URL.Query().Get("school_id")
	districtID := r.URL.Query().Get("district_id")
	groupID := r.URL.Query().Get("group_id")
	connectionID := r.URL.Query().Get("connection_id")
	ownerGroupID := r.URL.Query().Get("owner_group_id")

	// Exactly one scope must be provided
	scopeCount := 0
	if regionID != "" {
		scopeCount++
	}
	if schoolID != "" {
		scopeCount++
	}
	if districtID != "" {
		scopeCount++
	}
	if groupID != "" {
		scopeCount++
	}
	if connectionID != "" {
		scopeCount++
	}
	if ownerGroupID != "" {
		scopeCount++
	}
	if scopeCount != 1 {
		writeError(w, http.StatusBadRequest, "validation_error", "Exactly one of region_id, school_id, district_id, group_id, connection_id, or owner_group_id must be provided")
		return
	}

	// Re-check superuser from DB for authorization
	isSuperuser, err := isSuperuserFromDB(r.Context(), h.userRepo, claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to verify superuser status", "encryption", "verify_superuser")
		return
	}

	// Verify caller is a member of the requested scope (superusers bypass)
	if !isSuperuser {
		if regionID != "" {
			isMember, memberErr := h.regionRepo.IsUserInRegion(r.Context(), claims.UserID, regionID)
			if memberErr != nil {
				writeServerError(w, r, memberErr, "Failed to verify membership", "encryption", "check_membership")
				return
			}
			if !isMember {
				writeError(w, http.StatusForbidden, "forbidden", "You must be a member of this scope to view public keys")
				return
			}
		} else if schoolID != "" {
			userSchool, memberErr := h.schoolRepo.GetUserSchool(r.Context(), claims.UserID, schoolID)
			if memberErr != nil || userSchool == nil {
				writeError(w, http.StatusForbidden, "forbidden", "You must be a member of this scope to view public keys")
				return
			}
		} else if districtID != "" {
			schools, memberErr := h.schoolRepo.ListByDistrict(r.Context(), districtID)
			if memberErr != nil {
				writeServerError(w, r, memberErr, "Failed to verify membership", "encryption", "check_membership")
				return
			}
			isMember := false
			for _, school := range schools {
				userSchool, sErr := h.schoolRepo.GetUserSchool(r.Context(), claims.UserID, school.ID)
				if sErr == nil && userSchool != nil {
					isMember = true
					break
				}
			}
			if !isMember {
				writeError(w, http.StatusForbidden, "forbidden", "You must be a member of this scope to view public keys")
				return
			}
		} else if groupID != "" {
			signalGroup, sgErr := h.signalGroupRepo.GetByID(r.Context(), groupID)
			if sgErr != nil {
				if errors.Is(sgErr, database.ErrSignalGroupNotFound) {
					writeError(w, http.StatusNotFound, "not_found", "Signal group not found")
				} else {
					writeServerError(w, r, sgErr, "Failed to get signal group", "encryption", "get_signal_group")
				}
				return
			}
			if signalGroup.OwnerGroupID == nil {
				writeError(w, http.StatusBadRequest, "invalid_group_type", "Signal group does not have an owner group")
				return
			}
			isMember, memberErr := h.groupRepo.IsUserMember(r.Context(), *signalGroup.OwnerGroupID, claims.UserID)
			if memberErr != nil {
				writeServerError(w, r, memberErr, "Failed to verify membership", "encryption", "check_membership")
				return
			}
			if !isMember {
				writeError(w, http.StatusForbidden, "forbidden", "You must be a member of this scope to view public keys")
				return
			}
		} else if connectionID != "" {
			isMember, memberErr := h.connectionRepo.IsUserInConnection(r.Context(), claims.UserID, connectionID)
			if memberErr != nil {
				writeServerError(w, r, memberErr, "Failed to verify membership", "encryption", "check_membership")
				return
			}
			if !isMember {
				writeError(w, http.StatusForbidden, "forbidden", "You must be a member of this scope to view public keys")
				return
			}
		} else if ownerGroupID != "" {
			isMember, memberErr := h.groupRepo.IsUserMember(r.Context(), ownerGroupID, claims.UserID)
			if memberErr != nil {
				writeServerError(w, r, memberErr, "Failed to verify membership", "encryption", "check_membership")
				return
			}
			if !isMember {
				writeError(w, http.StatusForbidden, "forbidden", "You must be a member of this scope to view public keys")
				return
			}
		}
	}

	var keys []models.PublicKeyEntry
	var signalGroupForKeys *models.SignalGroup

	if regionID != "" {
		keys, err = h.encryptionKeyRepo.GetPublicKeysForRegion(r.Context(), regionID)
	} else if schoolID != "" {
		keys, err = h.encryptionKeyRepo.GetPublicKeysForSchool(r.Context(), schoolID)
	} else if districtID != "" {
		keys, err = h.encryptionKeyRepo.GetPublicKeysForDistrict(r.Context(), districtID)
	} else if groupID != "" {
		signalGroupForKeys, err = h.signalGroupRepo.GetByID(r.Context(), groupID)
		if err == nil && signalGroupForKeys != nil && signalGroupForKeys.OwnerGroupID != nil {
			keys, err = h.encryptionKeyRepo.GetPublicKeysForGroup(r.Context(), *signalGroupForKeys.OwnerGroupID, signalGroupForKeys.AccessTier)
		}
	} else if connectionID != "" {
		// Restricted (admin_only) connection chats encrypt their secret for
		// connection admins only; everything else defaults to all members.
		accessLevel := r.URL.Query().Get("access_level")
		if accessLevel != string(models.ConnectionAccessLevelAdminOnly) {
			accessLevel = string(models.ConnectionAccessLevelAllMembers)
		}
		keys, err = h.encryptionKeyRepo.GetPublicKeysForConnection(r.Context(), connectionID, accessLevel)
	} else if ownerGroupID != "" {
		// Fetch keys for a not-yet-created signal group: caller provides the
		// owner group id and the intended access tier so we can resolve
		// recipients without an existing signal group.
		accessTier := models.AccessTier(r.URL.Query().Get("access_tier"))
		switch accessTier {
		case models.AccessTierResident, models.AccessTierMember, models.AccessTierTrusted, models.AccessTierAdminOnly:
			// valid restricted tier
		default:
			writeError(w, http.StatusBadRequest, "validation_error", "access_tier must be one of: resident, member, trusted, admin_only")
			return
		}
		keys, err = h.encryptionKeyRepo.GetPublicKeysForGroup(r.Context(), ownerGroupID, accessTier)
	}

	if err != nil {
		writeServerError(w, r, err, "Failed to get public keys", "encryption", "get_public_keys")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"keys": keys,
	})
}

// GetPendingRekeys handles GET /api/v1/encryption/pending-rekeys
// Returns secrets where another user needs re-keying and the caller has a valid key
func (h *EncryptionHandler) GetPendingRekeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	if h.encryptedSecretRepo == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"pending_rekeys": []interface{}{},
		})
		return
	}

	rekeys, err := h.encryptedSecretRepo.GetPendingRekeys(r.Context(), claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to get pending re-keys", "encryption", "get_pending_rekeys")
		return
	}

	if rekeys == nil {
		rekeys = []database.PendingRekey{}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"pending_rekeys": rekeys,
	})
}

// GetKeyStatus handles GET /api/v1/encryption/key-status
// Reports how many of the caller's encrypted secrets are still waiting for a member to
// re-share access (placeholder or rekey_needed rows), so the client can show pending
// status until every link is usable.
func (h *EncryptionHandler) GetKeyStatus(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	pending := 0
	if h.encryptedSecretRepo != nil {
		var err error
		pending, err = h.encryptedSecretRepo.CountPendingForUser(r.Context(), claims.UserID)
		if err != nil {
			writeServerError(w, r, err, "Failed to get encryption key status", "encryption", "get_key_status")
			return
		}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"pending_secrets": pending,
	})
}

// SubmitRekeys handles POST /api/v1/encryption/rekey
// Accepts a batch of re-keyed wrapped DEKs
func (h *EncryptionHandler) SubmitRekeys(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	var req models.SubmitRekeysRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	if len(req.Rekeys) == 0 {
		writeError(w, http.StatusBadRequest, "validation_error", "At least one re-key entry is required")
		return
	}

	if h.encryptedSecretRepo == nil {
		writeError(w, http.StatusInternalServerError, "server_error", "Re-keying not available")
		return
	}

	// Validate all wrapped keys upfront
	for _, entry := range req.Rekeys {
		if err := validateWrappedDEK(entry.WrappedDEK); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_wrapped_key", err.Error())
			return
		}
	}

	// Authorize against the exact set of (secret, target) pairs the server
	// advertised to this caller as pending. GetPendingRekeys guarantees the
	// caller holds a valid (non-rekey-needed) key for the secret AND the target
	// genuinely needs re-keying. Without this, any member holding a secret could
	// overwrite an arbitrary entitled member's wrapped DEK with a forged blob.
	pending, err := h.encryptedSecretRepo.GetPendingRekeys(r.Context(), claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to load pending re-keys", "encryption", "submit_rekeys")
		return
	}
	allowed := make(map[string]bool, len(pending))
	for _, p := range pending {
		allowed[p.SecretID+"\x00"+p.TargetUserID] = true
	}

	// Lock the secrets' groups and connections (docs/LOCKING.md), then the caller's and the targets'
	// users and key rows (in user-id order), then accept only wraps made for the key currently
	// stored. A wrap for a replaced key is skipped and the row stays flagged. Only the secrets of
	// submitted entries in the caller's allowed pairs need their scopes locked.
	lockUserIDs := []string{claims.UserID}
	secretIDs := make([]string, 0, len(req.Rekeys))
	for _, entry := range req.Rekeys {
		lockUserIDs = append(lockUserIDs, entry.TargetUserID)
		if allowed[entry.SecretID+"\x00"+entry.TargetUserID] {
			secretIDs = append(secretIDs, entry.SecretID)
		}
	}

	var accepted []models.RekeyEntry
	if err := h.encryptedSecretRepo.InSecretScopesTx(r.Context(), h.db, secretIDs, func(tx *sql.Tx) error {
		accepted = accepted[:0]
		stored, err := database.LockPublicKeysTx(r.Context(), tx, lockUserIDs)
		if err != nil {
			return err
		}
		for _, entry := range req.Rekeys {
			if entry.SecretID == "" || entry.TargetUserID == "" || entry.WrappedDEK == "" {
				continue
			}
			if !allowed[entry.SecretID+"\x00"+entry.TargetUserID] {
				slog.WarnContext(r.Context(), "rejecting re-key: pair not in caller's pending set", "secret_id", entry.SecretID, "target_user_id", entry.TargetUserID, "caller_id", claims.UserID)
				continue
			}
			if cur, ok := stored[entry.TargetUserID]; !ok || entry.TargetPublicKey == "" || entry.TargetPublicKey != cur {
				slog.WarnContext(r.Context(), "rejecting re-key: wrapped for a replaced public key", "secret_id", entry.SecretID, "target_user_id", entry.TargetUserID, "caller_id", claims.UserID)
				continue
			}

			if err := h.encryptedSecretRepo.SubmitRekeyTx(r.Context(), tx, entry.SecretID, claims.UserID, entry.TargetUserID, entry.WrappedDEK); err != nil {
				if errors.Is(err, database.ErrNoPendingRekey) {
					slog.ErrorContext(r.Context(), "failed to submit re-key", "secret_id", entry.SecretID, "target_user_id", entry.TargetUserID, "error", err)
					continue
				}
				return err
			}
			accepted = append(accepted, entry)
		}
		return nil
	}); err != nil {
		if writeDeadlockRetry(w, err) {
			return
		}
		writeServerError(w, r, err, "Failed to submit re-keys", "encryption", "submit_rekeys")
		return
	}

	for _, entry := range accepted {
		if h.auditRepo != nil {
			auditDetails := map[string]interface{}{
				"target_user_id": entry.TargetUserID,
				"secret_id":      entry.SecretID,
			}
			if err := h.auditRepo.Log(r.Context(), &claims.UserID, models.AuditActionRekeySubmit, nil, &entry.SecretID, auditDetails); err != nil {
				slog.WarnContext(r.Context(), "failed to log rekey audit", "error", err)
			}
		}
	}
	successCount := len(accepted)

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rekeyed": successCount,
	})
}

// GetPendingGroupRotations handles GET /api/v1/encryption/pending-group-rotations
// Returns secrets that require a full DEK rotation (member was removed from group/connection).
// Unlike pending-rekeys (user key-pair rotation), these require the caller to generate a fresh DEK,
// re-encrypt the payload, and re-wrap for all surviving recipients.
func (h *EncryptionHandler) GetPendingGroupRotations(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	if h.encryptedSecretRepo == nil {
		writeJSON(w, http.StatusOK, map[string]interface{}{
			"pending_group_rotations": []interface{}{},
		})
		return
	}

	rotations, err := h.encryptedSecretRepo.GetPendingGroupRotations(r.Context(), claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to get pending group rotations", "encryption", "get_pending_group_rotations")
		return
	}

	if rotations == nil {
		rotations = []database.PendingGroupRotation{}
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"pending_group_rotations": rotations,
	})
}

// SubmitGroupRotation handles POST /api/v1/encryption/group-rekey
// Accepts a fully re-encrypted payload and wrapped keys for all surviving recipients.
// The caller must be in wrapped_keys to retain their own decrypt access after the rotation.
func (h *EncryptionHandler) SubmitGroupRotation(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	var req models.SubmitGroupRotationRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	if req.SecretID == "" || req.EncryptedPayload == "" || req.EncryptionIV == "" || len(req.WrappedKeys) == 0 {
		writeError(w, http.StatusBadRequest, "validation_error", "secret_id, encrypted_payload, encryption_iv, and wrapped_keys are required")
		return
	}

	callerIncluded := false
	for _, wk := range req.WrappedKeys {
		if wk.UserID == claims.UserID {
			callerIncluded = true
		}
		if err := validateWrappedDEK(wk.WrappedDEK); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_wrapped_key", err.Error())
			return
		}
	}
	if !callerIncluded {
		writeError(w, http.StatusBadRequest, "validation_error", "wrapped_keys must include an entry for the caller")
		return
	}

	if h.encryptedSecretRepo == nil {
		writeError(w, http.StatusInternalServerError, "server_error", "Encryption not available")
		return
	}

	if err := h.encryptedSecretRepo.SubmitGroupRotationChecked(r.Context(), req.SecretID, claims.UserID, req.EncryptedPayload, req.EncryptionIV, req.WrappedKeys, req.RecipientPublicKeys); err != nil {
		if writeDeadlockRetry(w, err) {
			return
		}
		if errors.Is(err, database.ErrRecipientKeysChanged) {
			writeError(w, http.StatusConflict, "recipient_keys_changed", "A recipient's encryption keys changed. Reload and try again.")
			return
		}
		msg := err.Error()
		if strings.Contains(msg, "no pending group rotation") {
			writeError(w, http.StatusForbidden, "forbidden", "No pending group rotation found for this secret")
			return
		}
		// The submitted wrapped_keys set must exactly match the surviving recipients; mismatches are
		// client errors, not server faults.
		if strings.Contains(msg, "wrapped_keys") || strings.Contains(msg, "current recipient") ||
			strings.Contains(msg, "surviving recipient") || strings.Contains(msg, "duplicate wrapped_key") {
			writeError(w, http.StatusBadRequest, "validation_error", "wrapped_keys must include exactly the current surviving recipients")
			return
		}
		writeServerError(w, r, err, "Failed to submit group rotation", "encryption", "submit_group_rotation")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"rotated": true,
	})
}

// ReportUndecryptable handles POST /api/v1/encryption/report-undecryptable
// Sets rekey_needed = TRUE on the caller's own encrypted_secret_keys row for a specific secret.
// This allows the caller to self-report that they have an undecryptable key and need a new one.
// Idempotent and only affects the caller's own access.
func (h *EncryptionHandler) ReportUndecryptable(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	var req map[string]string
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	secretID := req["secret_id"]
	if secretID == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "secret_id is required")
		return
	}

	if h.encryptedSecretRepo == nil {
		writeError(w, http.StatusInternalServerError, "server_error", "Encryption not available")
		return
	}

	if err := h.encryptedSecretRepo.FlagRekeyForCaller(r.Context(), secretID, claims.UserID); err != nil {
		if errors.Is(err, database.ErrEncryptedSecretNotFound) {
			writeError(w, http.StatusNotFound, "not_found", "No key found for this secret")
			return
		}
		writeServerError(w, r, err, "Failed to flag undecryptable key", "encryption", "report_undecryptable")
		return
	}

	writeJSON(w, http.StatusOK, map[string]interface{}{
		"flagged": true,
	})
}
