package main

import (
	"strings"
	"testing"
)

func TestCSPDirectives_ContainsFormAction(t *testing.T) {
	// This test verifies that the production CSP includes the form-action directive,
	// preventing form injection attacks like the one in https://github.com/opencrr/communityrapidresponse.net/issues/162
	if !strings.Contains(CSPDirectives, "form-action 'self'") {
		t.Errorf("CSPDirectives does not contain form-action 'self'. Got: %s", CSPDirectives)
	}
}

func TestCSPDirectives_DefaultSrcFirst(t *testing.T) {
	// Ensure default-src is the first directive (per CSP best practices)
	if !strings.HasPrefix(CSPDirectives, "default-src 'self'") {
		t.Errorf("CSPDirectives does not start with default-src 'self'. Got: %s", CSPDirectives)
	}
}
