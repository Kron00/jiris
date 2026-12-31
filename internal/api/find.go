package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/Kron00/jiris/internal/access"
	"github.com/Kron00/jiris/internal/cameras"
	"github.com/Kron00/jiris/internal/media"
	"github.com/Kron00/jiris/internal/model"
	"github.com/Kron00/jiris/internal/onvif"
	"github.com/Kron00/jiris/internal/store"
)

func (a *Server) discoverCameras(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	known, err := store.List[model.Camera](r.Context(), a.Store, store.Cameras)
	if err != nil {
		return err
	}
	hosts := map[string]bool{}
	for _, c := range known {
		if u, err := url.Parse(c.Main.URL); err == nil {
			hosts[u.Hostname()] = true
		}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	found, err := onvif.Discover(ctx)
	if err != nil {
		return err
	}
	type public struct {
		onvif.Found
		Added bool `json:"added"`
	}
	list := []public{}
	for _, f := range found {
		list = append(list, public{f, hosts[f.Address]})
	}
	return reply(w, 200, list)
}

type offered struct {
	URL       string  `json:"url"`
	Codec     string  `json:"codec,omitempty"`
	Width     int     `json:"width,omitempty"`
	Height    int     `json:"height,omitempty"`
	FPS       float64 `json:"fps,omitempty"`
	Suggested string  `json:"suggested,omitempty"`
}

func (a *Server) probeCamera(w http.ResponseWriter, r *http.Request, _ *access.Session) error {
	var in struct {
		Address  string `json:"address"`
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := read(r, &in); err != nil {
		return err
	}
	in.Address = strings.TrimSpace(in.Address)
	if in.Address == "" {
		return &model.Invalid{Code: "invalid", Field: "address", Message: "use the address of a camera"}
	}
	ctx, cancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer cancel()
	wrong := func(code string) error {
		return &model.Invalid{Code: code, Field: "address", Message: "the camera cannot be used: " + code}
	}
	answer := map[string]any{"maker": "", "model": "", "onvif_url": nil}
	var streams []offered
	if strings.HasPrefix(in.Address, "rtsp://") || strings.HasPrefix(in.Address, "rtsps://") {
		u, err := url.Parse(in.Address)
		if err != nil {
			return wrong(media.ProblemBadStream)
		}
		if u.User != nil && in.Username == "" { // people paste it like this
			in.Username = u.User.Username()
			in.Password, _ = u.User.Password()
		}
		u.User = nil
		streams = []offered{{URL: u.String()}}
	} else {
		if strings.Contains(in.Address, "://") && !strings.HasPrefix(in.Address, "http://") && !strings.HasPrefix(in.Address, "https://") {
			return wrong(media.ProblemBadStream)
		}
		c, err := onvif.Ask(ctx, in.Address, in.Username, in.Password)
		switch {
		case errors.Is(err, onvif.ErrLogin):
			return wrong(media.ProblemLogin)
		case errors.Is(err, onvif.ErrNone):
			return wrong(media.ProblemNoRoute)
		case err != nil:
			return wrong(media.ProblemBadStream)
		}
		answer["maker"], answer["model"], answer["onvif_url"] = c.Maker, c.Model, c.URL
		for _, s := range c.Streams {
			streams = append(streams, offered{URL: s.URL, Codec: s.Codec, Width: s.Width, Height: s.Height, FPS: s.FPS})
		}
	}
	// What a camera says about its streams is often wrong, so look at them, one after the other.
	var problem error
	good := []offered{}
	for _, s := range streams {
		look, cancel := context.WithTimeout(ctx, 6*time.Second)
		codec, width, height, err := cameras.Look(look, media.Source{URL: s.URL, Username: in.Username, Password: in.Password})
		cancel()
		if err != nil {
			problem = err
			continue
		}
		s.Codec, s.Width, s.Height = codec, width, height
		good = append(good, s)
	}
	if len(good) == 0 {
		var reason *media.SourceError
		if errors.As(problem, &reason) {
			return wrong(reason.Code)
		}
		return wrong(media.ProblemNoRoute)
	}
	main, sub := 0, -1
	for i, s := range good {
		if s.Width*s.Height > good[main].Width*good[main].Height {
			main = i
		}
	}
	for i, s := range good {
		if i != main && s.Width >= 320 && s.Width*s.Height < good[main].Width*good[main].Height && (sub < 0 || s.Width*s.Height < good[sub].Width*good[sub].Height) {
			sub = i
		}
	}
	good[main].Suggested = "main"
	if sub >= 0 {
		good[sub].Suggested = "sub"
	}
	answer["streams"] = good
	return reply(w, 200, answer)
}
