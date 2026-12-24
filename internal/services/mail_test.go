package services

import (
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
)

func TestNewMailService_ReturnsLobService(t *testing.T) {
	cfg := &config.Config{
		Lob: config.LobConfig{
			APIKey: "test_key",
		},
	}

	service, err := NewMailService(cfg, true)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	_, ok := service.(*LobService)
	if !ok {
		t.Error("Expected LobService")
	}
}
