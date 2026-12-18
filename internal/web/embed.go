package web

import "embed"

// Assets holds the embedded web UI (served offline by the daemon).
//
//go:embed static/*
var Assets embed.FS
