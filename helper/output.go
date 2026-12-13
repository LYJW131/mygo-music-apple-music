package main

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/SyngUp/amcore-hiro-go/player"
	"github.com/SyngUp/amcore-hiro-go/player/audio"
)

type remoteDevice struct {
	audio.Device
	Active bool `json:"active"`
}

// MyGo uses "default" for the route that follows the operating system.
func (s *remoteServer) outputDevices() (any, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	devices, err := player.OutputDevices(ctx)
	if err != nil && len(devices) == 0 {
		return nil, err
	}
	current := s.engine.State().Device
	out := make([]remoteDevice, 0, len(devices))
	for _, device := range devices {
		if device.ID == "" {
			device.ID = "default"
			device.Name = "System Audio Output"
		}
		out = append(out, remoteDevice{Device: device, Active: device.ID == current})
	}
	result := map[string]any{"devices": out}
	// The default endpoint is still useful on a machine without a device
	// enumeration service. Surface the partial result to diagnostic clients.
	if err != nil {
		result["enumerationError"] = err.Error()
	}
	return result, nil
}

func (s *remoteServer) useDevice(raw json.RawMessage) (any, error) {
	var opts player.OutputOptions
	if err := decodeParams(raw, &opts); err != nil {
		return nil, err
	}
	if opts.DeviceID == "default" {
		opts.DeviceID = ""
	}
	ctx, cancel := context.WithTimeout(s.ctx, 5*time.Second)
	defer cancel()
	if err := s.engine.SetOutput(ctx, opts); err != nil {
		code := "unavailable"
		if errors.Is(err, player.ErrBitPerfect) {
			code = "unsupported"
		}
		return nil, &rpcError{Code: code, Message: err.Error()}
	}
	return map[string]any{"ok": true, "device": s.engine.State().Device}, nil
}
