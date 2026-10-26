package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"

	"github.com/opencrr/communityrapidresponse.net/internal/database"
	"github.com/opencrr/communityrapidresponse.net/internal/middleware"
	"github.com/opencrr/communityrapidresponse.net/internal/models"
	appSentry "github.com/opencrr/communityrapidresponse.net/internal/sentry"
	"github.com/opencrr/communityrapidresponse.net/internal/services"
)

// RegionHandler handles region endpoints
type RegionHandler struct {
	regionRepo    *database.RegionRepository
	userRepo      *database.UserRepository
	mapboxService services.MapboxServiceInterface
	auditRepo     *database.AuditRepository
}

// NewRegionHandler creates a new region handler
func NewRegionHandler(regionRepo *database.RegionRepository, userRepo *database.UserRepository, mapboxService services.MapboxServiceInterface, auditRepo *database.AuditRepository) *RegionHandler {
	return &RegionHandler{
		regionRepo:    regionRepo,
		userRepo:      userRepo,
		mapboxService: mapboxService,
		auditRepo:     auditRepo,
	}
}

// List handles GET /api/v1/communities
// Superusers see all regions; regular users only see regions they belong to
func (h *RegionHandler) List(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())

	// Authentication required
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	// If ?mine=true, return only the user's own regions regardless of superuser status
	if r.URL.Query().Get("mine") == "true" {
		regions, err := h.regionRepo.ListForUser(r.Context(), claims.UserID)
		if err != nil {
			writeServerError(w, r, err, "Failed to list user regions", "regions", "list_for_user")
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"regions": regions})
		return
	}

	// Re-check superuser from DB for authorization
	isSuperuser, err := isSuperuserFromDB(r.Context(), h.userRepo, claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to verify superuser status", "region", "list_regions")
		return
	}

	// Superusers can see all regions and use filters
	if isSuperuser {
		// Parse query parameters
		var regionType *models.RegionType
		if t := r.URL.Query().Get("type"); t != "" {
			rt := models.RegionType(t)
			regionType = &rt
		}

		var parentID *string
		if p := r.URL.Query().Get("parent_id"); p != "" {
			parentID = &p
		}

		// Check for lat/lng to find regions containing a point
		latStr := r.URL.Query().Get("lat")
		lngStr := r.URL.Query().Get("lng")

		if latStr != "" && lngStr != "" {
			lat, err := strconv.ParseFloat(latStr, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_parameter", "Invalid latitude")
				return
			}
			lng, err := strconv.ParseFloat(lngStr, 64)
			if err != nil {
				writeError(w, http.StatusBadRequest, "invalid_parameter", "Invalid longitude")
				return
			}

			regions, err := h.regionRepo.GetRegionsContainingPoint(r.Context(), lat, lng)
			if err != nil {
				writeServerError(w, r, err, "Failed to query regions", "region", "list_regions")
				return
			}

			writeJSON(w, http.StatusOK, models.RegionListResponse{Regions: regions})
			return
		}

		// List all regions with optional filters
		regions, err := h.regionRepo.List(r.Context(), regionType, parentID)
		if err != nil {
			writeServerError(w, r, err, "Failed to list regions", "region", "list_regions")
			return
		}

		writeJSON(w, http.StatusOK, models.RegionListResponse{Regions: regions})
		return
	}

	// Regular users only see regions they belong to
	regions, err := h.regionRepo.ListForUser(r.Context(), claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to list regions", "region", "list_regions")
		return
	}

	writeJSON(w, http.StatusOK, models.RegionListResponse{Regions: regions})
}

// Get handles GET /api/v1/communities/:id
// Superusers can see any region; regular users can only see regions they belong to
func (h *RegionHandler) Get(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())

	// Authentication required
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	id := getPathParam(r, "id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing_parameter", "Community ID required")
		return
	}

	// Re-check superuser from DB for authorization
	isSuperuser, err := isSuperuserFromDB(r.Context(), h.userRepo, claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to verify superuser status", "region", "get_region")
		return
	}

	// Determine userID for filtering sub-regions
	// Superusers see all sub-regions (empty userID), regular users see only their accessible sub-regions
	filterUserID := ""
	if !isSuperuser {
		// Check membership first for regular users
		isMember, err := h.regionRepo.IsUserInRegion(r.Context(), claims.UserID, id)
		if err != nil {
			writeServerError(w, r, err, "Failed to check region access", "region", "get_region")
			return
		}
		if !isMember {
			writeError(w, http.StatusForbidden, "forbidden", "You do not have access to this region")
			return
		}
		filterUserID = claims.UserID
	}

	region, err := h.regionRepo.GetByIDWithDetails(r.Context(), id, filterUserID)
	if errors.Is(err, database.ErrRegionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "Community not found")
		return
	}
	if err != nil {
		writeServerError(w, r, err, "Failed to get region", "region", "get_region")
		return
	}

	// Add bootstrap mode info
	bootstrapMode, fullAdminCount, err := h.regionRepo.IsRegionInBootstrapMode(r.Context(), id)
	if err != nil {
		slog.WarnContext(r.Context(), "failed to check bootstrap mode", "error", err)
		// Non-fatal: continue with default values
	} else {
		region.BootstrapMode = bootstrapMode
		region.FullAdminCount = fullAdminCount
	}

	// Set membership flag — regular users already passed the membership check above;
	// for superusers, check explicitly
	if isSuperuser {
		isMember, err := h.regionRepo.IsUserInRegion(r.Context(), claims.UserID, id)
		if err != nil {
			slog.WarnContext(r.Context(), "failed to check superuser membership", "error", err)
		} else {
			region.IsMember = isMember
		}
	} else {
		region.IsMember = true
	}

	writeJSON(w, http.StatusOK, region)
}

// Create handles POST /api/v1/communities (admin only)
func (h *RegionHandler) Create(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	// Re-check superuser from DB for authorization
	isSuperuser, err := isSuperuserFromDB(r.Context(), h.userRepo, claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to verify superuser status", "region", "create_region")
		return
	}

	// Check verification status from DB (not claims, which may be stale)
	user, err := h.userRepo.GetByID(r.Context(), claims.UserID)
	if err != nil {
		if err == database.ErrUserNotFound {
			writeError(w, http.StatusUnauthorized, "unauthorized", "User not found")
			return
		}
		writeServerError(w, r, err, "Failed to get user verification status", "region", "create_region")
		return
	}

	// Debug logging for region creation authorization
	slog.DebugContext(r.Context(), "region create authorization", "user_id", claims.UserID, "is_superuser", isSuperuser, "postcard_verified", user.PostcardVerified, "vouch_verified", user.VouchVerified)

	// Require BOTH postcard AND vouch verification to create regions
	if !isSuperuser && (!user.PostcardVerified || !user.VouchVerified) {
		writeError(w, http.StatusForbidden, "forbidden", "Both postcard and vouch verification required to create communities")
		return
	}

	var req models.CreateRegionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	// Validate request
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "Community name is required")
		return
	}

	if req.Geometry == nil {
		writeError(w, http.StatusBadRequest, "validation_error", "Community geometry is required")
		return
	}

	if validationMsg := validateStruct(&req); validationMsg != "" {
		writeError(w, http.StatusBadRequest, "validation_error", validationMsg)
		return
	}

	// Convert geometry to GeoJSON string
	geoJSON, err := json.Marshal(req.Geometry)
	if err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", "Invalid geometry format")
		return
	}

	// Validate that the region is within US bounds (superusers can create regions anywhere)
	if !isSuperuser {
		withinUS, err := h.regionRepo.IsGeometryWithinUS(r.Context(), string(geoJSON))
		if err != nil {
			writeError(w, http.StatusBadRequest, "validation_error", "Invalid geometry - could not validate location")
			return
		}
		if !withinUS {
			writeError(w, http.StatusBadRequest, "validation_error", "Community must be within the United States or its territories")
			return
		}
	}

	// Validate that the region is within a region the user has admin access to
	// Superusers bypass this check and can create regions anywhere
	if !isSuperuser {
		contained, err := h.regionRepo.IsContainedInAdminRegion(r.Context(), claims.UserID, string(geoJSON))
		if err != nil {
			writeServerError(w, r, err, "Failed to validate region boundary", "region", "admin_containment_check")
			return
		}
		if !contained {
			// Get user's admin regions to include in error response
			adminRegions, err := h.regionRepo.GetUserAdminRegions(r.Context(), claims.UserID)
			if err != nil {
				slog.WarnContext(r.Context(), "failed to get admin regions for error response", "error", err)
				adminRegions = nil
			}

			regionList := make([]map[string]string, 0, len(adminRegions))
			for _, region := range adminRegions {
				regionList = append(regionList, map[string]string{
					"id":   region.ID,
					"name": region.Name,
					"type": string(region.RegionType),
				})
			}

			writeJSON(w, http.StatusForbidden, map[string]interface{}{
				"error":         "outside_admin_regions",
				"message":       "Community must be within a community you have admin access to",
				"admin_regions": regionList,
			})
			return
		}
	}

	// Auto-create parent regions if needed (for county and city types)
	parentRegionID := req.ParentRegionID
	parentIsNewlyCreated := false
	if parentRegionID == nil || *parentRegionID == "" {
		autoParentID, isNew, err := h.autoCreateParentRegions(r.Context(), req, claims.UserID)
		if err != nil {
			slog.ErrorContext(r.Context(), "failed to auto-create parent regions", "error", err)
			_ = appSentry.CaptureErrorWithContext(r.Context(), err, "component", "region", "operation", "auto_create_parents")
			writeError(w, http.StatusBadRequest, "validation_error", err.Error())
			return
		}
		parentRegionID = autoParentID
		parentIsNewlyCreated = isNew
	}

	// For non-superusers creating state regions: reject if no parent
	if !isSuperuser && req.Type == models.RegionTypeState && parentRegionID == nil {
		writeError(w, http.StatusBadRequest, "validation_error", "only superusers can create state regions")
		return
	}

	// Validate type/parent hierarchy
	if err := h.validateTypeParentHierarchy(r, req.Type, parentRegionID); err != nil {
		writeError(w, http.StatusBadRequest, "validation_error", err.Error())
		return
	}

	// For non-superusers: validate parent authority and geometric containment
	// Always check containment (whether parent is newly-created or existing).
	// Only check authority for existing parents (not newly-created in this request).
	if !isSuperuser && parentRegionID != nil {
		// Always check if new geometry is contained by parent (or parent's ancestor with geometry)
		contained, err := h.regionRepo.IsGeometryContainedByParent(r.Context(), *parentRegionID, string(geoJSON))
		if err != nil {
			writeServerError(w, r, err, "Failed to validate geometric containment", "region", "geometry_containment_check")
			return
		}
		if !contained {
			writeError(w, http.StatusBadRequest, "containment_error", "New region must be contained within the parent region")
			return
		}

		// Check authority only for existing parents (not newly-created in this request)
		if !parentIsNewlyCreated {
			isParentAdmin, err := h.regionRepo.IsUserAdmin(r.Context(), claims.UserID, *parentRegionID)
			if err != nil {
				writeServerError(w, r, err, "Failed to validate parent authority", "region", "parent_auth_check")
				return
			}
			if !isParentAdmin {
				writeError(w, http.StatusForbidden, "forbidden", "You must be an admin of the parent region to create a sub-region")
				return
			}
		}
	}

	// Create region
	region := &models.GeographicRegion{
		Name:           req.Name,
		RegionType:     req.Type,
		ParentRegionID: parentRegionID,
		CreatedBy:      &claims.UserID,
	}

	if err := h.regionRepo.Create(r.Context(), region, string(geoJSON)); err != nil {
		writeServerError(w, r, err, "Failed to create region", "region", "create_region")
		return
	}

	// Add creator as admin of the region
	if err := h.regionRepo.AddUserToRegion(r.Context(), claims.UserID, region.ID, true); err != nil {
		slog.WarnContext(r.Context(), "failed to add creator as admin", "error", err)
	}

	// Audit log: region created
	if h.auditRepo != nil {
		resourceType := "region"
		logAuditError(r, h.auditRepo.Log(r.Context(), &claims.UserID, models.AuditActionRegionCreated, &resourceType, &region.ID, map[string]interface{}{
			"name":        region.Name,
			"region_type": string(region.RegionType),
			"parent_id":   parentRegionID,
		}), "region_created")
	}

	writeJSON(w, http.StatusCreated, map[string]string{
		"region_id":  region.ID,
		"name":       region.Name,
		"created_by": claims.UserID,
	})
}

// Update handles PUT /api/v1/communities/:id (admin only)
func (h *RegionHandler) Update(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	id := getPathParam(r, "id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing_parameter", "Community ID required")
		return
	}

	// Check if region exists
	_, err := h.regionRepo.GetByID(r.Context(), id)
	if errors.Is(err, database.ErrRegionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "Community not found")
		return
	}
	if err != nil {
		writeServerError(w, r, err, "Failed to get region", "region", "update_region")
		return
	}

	// Re-check superuser from DB for authorization
	isSuperuser, err := isSuperuserFromDB(r.Context(), h.userRepo, claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to verify superuser status", "region", "update_region")
		return
	}

	// Check if user is admin of this region (or superuser)
	if !isSuperuser {
		isAdmin, err := h.regionRepo.IsUserAdmin(r.Context(), claims.UserID, id)
		if err != nil {
			writeServerError(w, r, err, "Failed to check permissions", "region", "update_region")
			return
		}
		if !isAdmin {
			writeError(w, http.StatusForbidden, "forbidden", "You must be an admin of this community to update it")
			return
		}
	}

	var req models.UpdateRegionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "Invalid request body")
		return
	}

	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "validation_error", "Community name is required")
		return
	}

	if validationMsg := validateStruct(&req); validationMsg != "" {
		writeError(w, http.StatusBadRequest, "validation_error", validationMsg)
		return
	}

	if err := h.regionRepo.Update(r.Context(), id, req.Name); err != nil {
		writeServerError(w, r, err, "Failed to update region", "region", "update_region")
		return
	}

	// Audit log: region updated
	if h.auditRepo != nil {
		resourceType := "region"
		logAuditError(r, h.auditRepo.Log(r.Context(), &claims.UserID, models.AuditActionRegionUpdated, &resourceType, &id, map[string]interface{}{
			"new_name": req.Name,
		}), "region_updated")
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Community updated successfully",
		"id":      id,
		"name":    req.Name,
	})
}

// Delete handles DELETE /api/v1/communities/:id (superuser only)
func (h *RegionHandler) Delete(w http.ResponseWriter, r *http.Request) {
	claims := middleware.GetUserFromContext(r.Context())
	if claims == nil {
		writeError(w, http.StatusUnauthorized, "unauthorized", "Authentication required")
		return
	}

	// Re-check superuser from DB for authorization
	isSuperuser, err := isSuperuserFromDB(r.Context(), h.userRepo, claims.UserID)
	if err != nil {
		writeServerError(w, r, err, "Failed to verify superuser status", "region", "delete_region")
		return
	}

	// Only superusers can delete communities
	if !isSuperuser {
		writeError(w, http.StatusForbidden, "forbidden", "Only superusers can delete communities")
		return
	}

	id := getPathParam(r, "id")
	if id == "" {
		writeError(w, http.StatusBadRequest, "missing_parameter", "Community ID required")
		return
	}

	// Check if region exists
	region, err := h.regionRepo.GetByID(r.Context(), id)
	if errors.Is(err, database.ErrRegionNotFound) {
		writeError(w, http.StatusNotFound, "not_found", "Community not found")
		return
	}
	if err != nil {
		writeServerError(w, r, err, "Failed to get region", "region", "delete_region")
		return
	}

	if err := h.regionRepo.Delete(r.Context(), id); err != nil {
		writeServerError(w, r, err, "Failed to delete region", "region", "delete_region")
		return
	}

	// Audit log: region deleted
	if h.auditRepo != nil {
		resourceType := "region"
		logAuditError(r, h.auditRepo.Log(r.Context(), &claims.UserID, models.AuditActionRegionDeleted, &resourceType, &id, map[string]interface{}{
			"name":        region.Name,
			"region_type": string(region.RegionType),
		}), "region_deleted")
	}

	writeJSON(w, http.StatusOK, map[string]string{
		"message": "Community deleted successfully",
		"id":      id,
		"name":    region.Name,
	})
}

// GetAdminCount returns the number of admins for a region (used by other handlers)
func (h *RegionHandler) GetAdminCount(r *http.Request, regionID string) (int, error) {
	return h.regionRepo.GetAdminCount(r.Context(), regionID)
}

// IsUserAdmin checks if a user is an admin (exported for middleware)
func (h *RegionHandler) IsUserAdmin(r *http.Request, userID, regionID string) (bool, error) {
	return h.regionRepo.IsUserAdmin(r.Context(), userID, regionID)
}

// autoCreateParentRegions auto-creates parent regions for county and city types
// Returns the parent region ID to use, or nil if no parent is needed
// State and county names are auto-detected from the geometry location using reverse geocoding
func (h *RegionHandler) autoCreateParentRegions(ctx context.Context, req models.CreateRegionRequest, userID string) (*string, bool, error) {
	// Calculate centroid of the geometry for boundary lookups
	centroid := calculateGeometryCentroid(req.Geometry)
	lat := centroid[1]
	lng := centroid[0]

	switch req.Type {
	case models.RegionTypeState:
		// State has no parent
		return nil, false, nil

	case models.RegionTypeCounty:
		// County needs a State parent - detect state from location
		stateName := req.StateName
		if stateName == "" {
			// Auto-detect state from coordinates using reverse geocoding
			detectedState, err := h.detectStateFromCoordinates(ctx, lat, lng)
			if err != nil {
				return nil, false, fmt.Errorf("could not determine state for coordinates (%f, %f): %w", lat, lng, err)
			}
			stateName = detectedState
			slog.Info("auto-detected state", "state", stateName)
		}

		stateID, isNew, err := h.getOrCreateStateRegion(ctx, stateName, lat, lng, userID)
		if err != nil {
			return nil, false, err
		}
		return &stateID, isNew, nil

	case models.RegionTypeCity:
		// City needs County and State parents - detect both from location
		stateName := req.StateName
		countyName := req.CountyName

		if stateName == "" || countyName == "" {
			// Auto-detect county and state from coordinates
			countyBoundary, err := h.mapboxService.GetCountyForCoordinates(ctx, lat, lng, "")
			if err != nil {
				return nil, false, fmt.Errorf("could not determine county for coordinates (%f, %f): %w", lat, lng, err)
			}
			if countyName == "" {
				countyName = countyBoundary.Name
			}
			if stateName == "" {
				stateName = countyBoundary.State
			}
			slog.Info("auto-detected county and state", "county", countyName, "state", stateName)
		}

		// First, get or create the state
		stateID, _, err := h.getOrCreateStateRegion(ctx, stateName, lat, lng, userID)
		if err != nil {
			return nil, false, err
		}

		// Then, get or create the county
		countyID, isNew, err := h.getOrCreateCountyRegion(ctx, countyName, stateName, lat, lng, stateID, userID)
		if err != nil {
			return nil, false, err
		}
		return &countyID, isNew, nil

	case models.RegionTypeNeighborhood:
		// Neighborhood requires an existing City or Locality parent
		return nil, false, errors.New("neighborhood regions must have a city or locality parent")

	case models.RegionTypeCityBlock:
		// CityBlock requires an existing Neighborhood parent
		return nil, false, errors.New("city block regions require parent_id of an existing neighborhood region")
	}

	return nil, false, nil
}

// detectStateFromCoordinates uses reverse geocoding to determine the state for given coordinates
func (h *RegionHandler) detectStateFromCoordinates(ctx context.Context, lat, lng float64) (string, error) {
	// Use the county lookup which also returns state information
	countyBoundary, err := h.mapboxService.GetCountyForCoordinates(ctx, lat, lng, "")
	if err != nil {
		return "", err
	}
	if countyBoundary.State == "" {
		return "", fmt.Errorf("could not determine state from coordinates (%f, %f): reverse geocode returned no state", lat, lng)
	}
	return countyBoundary.State, nil
}

// getOrCreateStateRegion finds an existing state region or creates a new one
// Returns (id, isNewlyCreated, error)
func (h *RegionHandler) getOrCreateStateRegion(ctx context.Context, stateName string, lat, lng float64, userID string) (string, bool, error) {
	// Check if state region already exists
	existingState, err := h.regionRepo.GetByNameAndType(ctx, stateName, models.RegionTypeState)
	if err == nil && existingState != nil {
		slog.Info("found existing state region", "name", stateName, "region_id", existingState.ID)
		return existingState.ID, false, nil
	}

	// State doesn't exist - fetch boundary and create it
	slog.Info("creating new state region", "name", stateName)
	stateBoundary, err := h.mapboxService.GetStateBoundary(ctx, stateName, lat, lng)
	if err != nil {
		return "", false, err
	}

	newState := &models.GeographicRegion{
		Name:       stateBoundary.Name,
		RegionType: models.RegionTypeState,
		CreatedBy:  &userID,
	}

	if err := h.regionRepo.Create(ctx, newState, stateBoundary.GeoJSON); err != nil {
		return "", false, err
	}

	slog.Info("created state region", "name", newState.Name, "region_id", newState.ID)
	return newState.ID, true, nil
}

// getOrCreateCountyRegion finds an existing county region or creates a new one
// Returns (id, isNewlyCreated, error)
func (h *RegionHandler) getOrCreateCountyRegion(ctx context.Context, countyName, stateName string, lat, lng float64, stateRegionID string, userID string) (string, bool, error) {
	// Check if county region already exists
	existingCounty, err := h.regionRepo.GetByNameAndType(ctx, countyName, models.RegionTypeCounty)
	if err == nil && existingCounty != nil {
		slog.Info("found existing county region", "name", countyName, "region_id", existingCounty.ID)
		return existingCounty.ID, false, nil
	}

	// County doesn't exist - fetch boundary and create it
	slog.Info("creating new county region", "name", countyName)
	countyBoundary, err := h.mapboxService.GetCountyBoundary(ctx, countyName, stateName, lat, lng)
	if err != nil {
		return "", false, err
	}

	newCounty := &models.GeographicRegion{
		Name:           countyBoundary.Name,
		RegionType:     models.RegionTypeCounty,
		ParentRegionID: &stateRegionID,
		CreatedBy:      &userID,
	}

	if err := h.regionRepo.Create(ctx, newCounty, countyBoundary.GeoJSON); err != nil {
		return "", false, err
	}

	slog.Info("created county region", "name", newCounty.Name, "region_id", newCounty.ID)
	return newCounty.ID, true, nil
}

// calculateGeometryCentroid calculates the centroid of a GeoJSON polygon or multipolygon
// Returns [lng, lat]
func calculateGeometryCentroid(geom *models.GeoJSONGeometry) [2]float64 {
	if geom == nil || geom.Coordinates == nil {
		return [2]float64{0, 0}
	}

	// Get the outer ring based on geometry type
	var ring [][]float64

	switch geom.Type {
	case "Polygon":
		// Polygon: coordinates is [][][]float64 - array of rings
		// But JSON unmarshal produces []interface{}
		coords, ok := geom.Coordinates.([][][]float64)
		if ok && len(coords) > 0 && len(coords[0]) > 0 {
			ring = coords[0]
		} else {
			// Try interface{} slice unmarshaling (from JSON)
			coordsIface, ok := geom.Coordinates.([]interface{})
			if !ok || len(coordsIface) == 0 {
				return [2]float64{0, 0}
			}
			// First element is the outer ring
			outerRing, ok := coordsIface[0].([]interface{})
			if !ok || len(outerRing) == 0 {
				return [2]float64{0, 0}
			}
			// Extract coords from interface slice
			for _, point := range outerRing {
				pointArr, ok := point.([]interface{})
				if ok && len(pointArr) >= 2 {
					lng, _ := pointArr[0].(float64)
					lat, _ := pointArr[1].(float64)
					ring = append(ring, []float64{lng, lat})
				}
			}
		}

	case "MultiPolygon":
		// MultiPolygon: coordinates is [][][][]float64 - array of polygons
		coords, ok := geom.Coordinates.([][][][]float64)
		if !ok || len(coords) == 0 || len(coords[0]) == 0 || len(coords[0][0]) == 0 {
			// Try interface{} slice unmarshaling
			coordsIface, ok := geom.Coordinates.([]interface{})
			if !ok || len(coordsIface) == 0 {
				return [2]float64{0, 0}
			}
			// Use first polygon's outer ring from interface
			polygon, ok := coordsIface[0].([]interface{})
			if !ok || len(polygon) == 0 {
				return [2]float64{0, 0}
			}
			outerRing, ok := polygon[0].([]interface{})
			if !ok || len(outerRing) == 0 {
				return [2]float64{0, 0}
			}
			// Extract coords from interface slice
			for _, point := range outerRing {
				pointArr, ok := point.([]interface{})
				if ok && len(pointArr) >= 2 {
					lng, _ := pointArr[0].(float64)
					lat, _ := pointArr[1].(float64)
					ring = append(ring, []float64{lng, lat})
				}
			}
		} else {
			ring = coords[0][0] // First polygon's outer ring
		}

	default:
		// Try generic interface slice handling for JSON unmarshaled data
		coords, ok := geom.Coordinates.([]interface{})
		if !ok || len(coords) == 0 {
			return [2]float64{0, 0}
		}
		// Assume Polygon-like structure
		outerRing, ok := coords[0].([]interface{})
		if !ok || len(outerRing) == 0 {
			return [2]float64{0, 0}
		}
		for _, point := range outerRing {
			pointArr, ok := point.([]interface{})
			if ok && len(pointArr) >= 2 {
				lng, _ := pointArr[0].(float64)
				lat, _ := pointArr[1].(float64)
				ring = append(ring, []float64{lng, lat})
			}
		}
	}

	if len(ring) == 0 {
		return [2]float64{0, 0}
	}

	// Calculate centroid from the outer ring
	var sumLng, sumLat float64
	for _, coord := range ring {
		if len(coord) >= 2 {
			sumLng += coord[0]
			sumLat += coord[1]
		}
	}

	n := float64(len(ring))
	if n == 0 {
		return [2]float64{0, 0}
	}

	return [2]float64{sumLng / n, sumLat / n}
}

// validateTypeParentHierarchy validates the region type and parent combination
// Hierarchy: State -> County -> City -> Locality -> Neighborhood -> CityBlock
// Rules:
// - State cannot have a parent
// - County must have a State parent
// - City must have a County parent
// - Locality must have a City parent
// - Neighborhood must have a City or Locality parent
// - City Block must have a Neighborhood parent
func (h *RegionHandler) validateTypeParentHierarchy(r *http.Request, regionType models.RegionType, parentID *string) error {
	switch regionType {
	case models.RegionTypeState:
		// State cannot have a parent
		if parentID != nil && *parentID != "" {
			return errors.New("state regions cannot have a parent region")
		}

	case models.RegionTypeCounty:
		// County must have a State parent
		if parentID == nil || *parentID == "" {
			return errors.New("county regions must have a state parent")
		}
		parent, err := h.regionRepo.GetByID(r.Context(), *parentID)
		if err != nil {
			return errors.New("parent region not found")
		}
		if parent.RegionType != models.RegionTypeState {
			return errors.New("county regions must have a state parent")
		}

	case models.RegionTypeCity:
		// City must have a County parent
		if parentID == nil || *parentID == "" {
			return errors.New("city regions must have a county parent")
		}
		parent, err := h.regionRepo.GetByID(r.Context(), *parentID)
		if err != nil {
			return errors.New("parent region not found")
		}
		if parent.RegionType != models.RegionTypeCounty {
			return errors.New("city regions must have a county parent")
		}

	case models.RegionTypeLocality:
		// Locality must have a City parent
		if parentID == nil || *parentID == "" {
			return errors.New("locality regions must have a city parent")
		}
		parent, err := h.regionRepo.GetByID(r.Context(), *parentID)
		if err != nil {
			return errors.New("parent region not found")
		}
		if parent.RegionType != models.RegionTypeCity {
			return errors.New("locality regions must have a city parent")
		}

	case models.RegionTypeNeighborhood:
		// Neighborhood must have a City or Locality parent
		if parentID == nil || *parentID == "" {
			return errors.New("neighborhood regions must have a city or locality parent")
		}
		parent, err := h.regionRepo.GetByID(r.Context(), *parentID)
		if err != nil {
			return errors.New("parent region not found")
		}
		if parent.RegionType != models.RegionTypeCity && parent.RegionType != models.RegionTypeLocality {
			return errors.New("neighborhood regions must have a city or locality parent")
		}

	case models.RegionTypeCityBlock:
		// City Block must have a Neighborhood parent
		if parentID == nil || *parentID == "" {
			return errors.New("city block regions must have a neighborhood parent")
		}
		parent, err := h.regionRepo.GetByID(r.Context(), *parentID)
		if err != nil {
			return errors.New("parent region not found")
		}
		if parent.RegionType != models.RegionTypeNeighborhood {
			return errors.New("city block regions must have a neighborhood parent")
		}
	}

	return nil
}

