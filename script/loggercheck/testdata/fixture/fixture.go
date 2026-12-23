// SPDX-License-Identifier: Apache-2.0
// Copyright (C) 2026 The go-fabric Authors.

// Package fixture is the loggercheck guard's negative case: the
// functions named dropped… build a config that has a Logger field without
// passing one, and the guard must flag each; the passed… ones pass.
package fixture

import "log/slog"

// Config is a component's configuration with an injected logger.
type Config struct {
	Name   string
	Logger *slog.Logger
}

// plain has no Logger field; the guard does not judge it.
type plain struct{ Name string }

func droppedKeyed() Config { return Config{Name: "a"} }

func droppedPointer() *Config { return &Config{Name: "b"} }

func droppedOther(log *slog.Logger) Config {
	cfg := Config{Name: "c"}
	other := Config{}
	other.Logger = log
	_ = other
	return cfg
}

func passedKeyed(log *slog.Logger) Config { return Config{Name: "d", Logger: log} }

func passedAssigned(log *slog.Logger) Config {
	cfg := Config{Name: "e"}
	cfg.Logger = log
	return cfg
}

func passedPointer(log *slog.Logger) *Config {
	cfg := &Config{Name: "f"}
	cfg.Name, cfg.Logger = "g", log
	return cfg
}

func passedVar(log *slog.Logger) Config {
	var cfg = Config{}
	cfg.Logger = log
	return cfg
}

func notJudged() plain { return plain{Name: "h"} }

// defaults is a default its callers complete; the guard flags it too.
func defaults() Config { return Config{Name: "default"} }

func droppedDefault() Config {
	cfg := defaults()
	cfg.Name = "i"
	return cfg
}

func passedDefault(log *slog.Logger) Config {
	cfg, _ := defaults(), 0
	cfg.Logger = log
	return cfg
}

func passedValidation() error {
	_ = defaults()
	return nil
}

func passedCompleted(log *slog.Logger) Config {
	cfg := passedKeyed(log)
	cfg.Name = "j"
	return cfg
}
