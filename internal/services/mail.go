package services

import (
	"log/slog"

	"github.com/opencrr/communityrapidresponse.net/internal/config"
)

// NewMailService creates the Lob mail service.
// allowMock should be true only for non-production environments to allow mock mode.
func NewMailService(cfg *config.Config, allowMock bool) (PostgridServiceInterface, error) {
	slog.Info("using lob as mail provider", "data_retention", "90 days")
	return NewLobService(&cfg.Lob, allowMock), nil
}
