package server

import (
	"context"
	"net/http"

	"github.com/daknoblo/MediaManager/internal/library"
	"github.com/daknoblo/MediaManager/internal/media"
)

type scanViewKey struct{}

func (s *Server) scanView(ctx context.Context) *library.View {
	if v, ok := ctx.Value(scanViewKey{}).(*library.View); ok {
		return v
	}
	return s.library.View(ctx)
}

// Keep the view request-local: the next poll must observe mutations and new scans.
func (s *Server) withScanView(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(w, r.WithContext(context.WithValue(r.Context(), scanViewKey{}, s.scanView(r.Context()))))
	}
}

func (s *Server) currentRun(ctx context.Context) (*media.ScanRun, error) {
	if v, ok := ctx.Value(scanViewKey{}).(*library.View); ok {
		return v.Run, v.Err
	}
	return s.library.CurrentRun(ctx)
}
