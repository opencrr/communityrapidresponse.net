package services

import (
	"strings"

	"github.com/opencrr/communityrapidresponse.net/internal/models"
)

// AddressValidationResult represents the result of address validation
type AddressValidationResult struct {
	IsDeliverable       bool
	Deliverability      string
	IsPOBox             bool
	IsCMRA              bool
	IsCommercial        bool   // true if address is a business/commercial address
	AddressType         string // "residential", "commercial", or empty if unknown
	Reason              string
	StandardizedAddress *models.Address
}

// returnAddress holds the configured return address for postcards
type returnAddress struct {
	Name    string
	Line1   string
	City    string
	State   string
	Zip     string
	Country string
}

// isPOBoxAddress checks if an address line contains a PO Box pattern
func isPOBoxAddress(line string) bool {
	normalized := strings.ToLower(line)
	// Remove periods and extra spaces for normalization
	normalized = strings.ReplaceAll(normalized, ".", "")
	normalized = strings.ReplaceAll(normalized, "  ", " ")
	// Check various patterns: "po box", "pobox", "p o box"
	return strings.Contains(normalized, "po box") ||
		strings.Contains(normalized, "pobox") ||
		strings.Contains(normalized, "p o box")
}
