package server

import (
	"errors"
	"fmt"
	"net/http"

	"golalink/internal/protocol"
	"golalink/internal/recommend"
)

// The recommendation routes are Golalink's own; Lavalink has no equivalent. They
// answer with candidates and change nothing: no player is read or started, and
// queueing a track stays the client's decision.

// maxExcluded bounds the recently played tracks of one request.
const maxExcluded = 500

// decodeSeeds reads encoded tracks from a request and names the one at fault.
func decodeSeeds(field string, encoded []string) ([]*protocol.Track, error) {
	tracks := make([]*protocol.Track, 0, len(encoded))
	for i, v := range encoded {
		t, err := protocol.Decode(v)
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", field, i, err)
		}
		// A preview has the length of its clip, which would keep it from being
		// recognised as the song it is a clip of.
		if ext, ok := protocol.DecodeExtension(v); ok && ext.IsPreview {
			t.Info.Length = 0
		}
		tracks = append(tracks, t)
	}
	return tracks, nil
}

func (s *Server) recommendations(w http.ResponseWriter, r *http.Request) {
	if s.deps.Recommend == nil {
		s.fail(w, r, http.StatusNotImplemented, "recommendations are disabled in the configuration")
		return
	}
	var body struct {
		SeedTracks    []string `json:"seedTracks"`
		ExcludeTracks []string `json:"excludeTracks"`
		Limit         *int     `json:"limit"`
		Providers     []string `json:"providers"`
		Fallback      *bool    `json:"fallback"`
		MaxPerArtist  *int     `json:"maxPerArtist"`
	}
	if !s.decode(w, r, &body) {
		return
	}
	limits := s.deps.Recommend.Config()
	// Checked before decoding, so a long list is refused without the work.
	if len(body.SeedTracks) == 0 || len(body.SeedTracks) > limits.MaxSeeds {
		s.fail(w, r, 400, fmt.Sprintf("seedTracks must hold 1..%d encoded tracks", limits.MaxSeeds))
		return
	}
	if len(body.ExcludeTracks) > maxExcluded {
		s.fail(w, r, 400, fmt.Sprintf("excludeTracks must hold at most %d encoded tracks", maxExcluded))
		return
	}
	req := recommend.Request{Providers: body.Providers, Fallback: true, Limit: limits.DefaultLimit, MaxPerArtist: limits.MaxPerArtist}
	var err error
	if req.Seeds, err = decodeSeeds("seedTracks", body.SeedTracks); err == nil {
		req.Exclude, err = decodeSeeds("excludeTracks", body.ExcludeTracks)
	}
	if err != nil {
		s.fail(w, r, 400, err.Error())
		return
	}
	if body.Fallback != nil {
		req.Fallback = *body.Fallback
	}
	if body.Limit != nil {
		if *body.Limit < 1 || *body.Limit > limits.MaxLimit {
			s.fail(w, r, 400, fmt.Sprintf("limit must be 1..%d", limits.MaxLimit))
			return
		}
		req.Limit = *body.Limit
	}
	if body.MaxPerArtist != nil {
		if *body.MaxPerArtist < 1 {
			s.fail(w, r, 400, "maxPerArtist must be at least 1")
			return
		}
		req.MaxPerArtist = *body.MaxPerArtist
	}
	result, err := s.deps.Recommend.Recommend(r.Context(), req)
	var bad *recommend.RequestError
	switch {
	case err == nil:
		s.json(w, http.StatusOK, result)
	case errors.As(err, &bad):
		s.fail(w, r, 400, err.Error())
	case r.Context().Err() != nil:
		// The client is gone, so there is nobody to answer.
	default:
		s.fail(w, r, http.StatusServiceUnavailable, "recommendations failed: "+err.Error())
	}
}

func (s *Server) recommendationProviders(w http.ResponseWriter, r *http.Request) {
	if s.deps.Recommend == nil {
		s.fail(w, r, http.StatusNotImplemented, "recommendations are disabled in the configuration")
		return
	}
	s.json(w, http.StatusOK, protocol.Object{"providers": s.deps.Recommend.Providers()})
}
