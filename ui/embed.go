package ui

import "embed"

// Assets bundles the embedded single-owner web frontend into the Go binary
// so CGO_ENABLED=0 builds stay completely self-contained.
//
//go:embed index.html styles.css app.js theme.js favicon.svg
var Assets embed.FS
