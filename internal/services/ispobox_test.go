package services

import "testing"

func TestIsPOBoxAddress(t *testing.T) {
	tests := []struct {
		line     string
		expected bool
	}{
		{"PO Box 123", true},
		{"P.O. Box 456", true},
		{"P.O.Box 789", true},
		{"po box 101", true},
		{"P O Box 202", true},
		{"123 Main St", false},
		{"123 Postal Road", false},
		{"Box Canyon Drive", false},
		{"POBox 303", true},
	}

	for _, tt := range tests {
		result := isPOBoxAddress(tt.line)
		if result != tt.expected {
			t.Errorf("isPOBoxAddress(%q) = %v, expected %v", tt.line, result, tt.expected)
		}
	}
}
