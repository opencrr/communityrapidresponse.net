package services

import (
	"testing"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
)

func TestNewMailService_Lob(t *testing.T) {
	cfg := &config.Config{
		Lob: config.LobConfig{
			APIKey: "",
		},
	}

	service, err := NewMailService(cfg, true)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}

	if _, ok := service.(*LobService); !ok {
		t.Error("Expected LobService")
	}
}
