package main

import "embed"

// staticFiles is the web UI, embedded into the binary so a single file is
// enough to run. The canonical source lives in ui/; Vite builds it into
// go/static/, and this is the copy go:embed reads at build time (embed cannot
// reference paths outside the module).
//
// go/static/ is generated and gitignored. Only the empty .gitkeep is tracked
// so the pattern always matches on a fresh clone; `make build` (or `make ui`)
// fills it. A binary built without that step serves a "UI not built" page.
//
// At runtime the embedded copy is what gets served from / — unless
// ENEVERRE_STATIC_DIR points at a directory on disk, which takes precedence so
// live UI edits don't require a rebuild (`ENEVERRE_STATIC_DIR=go/static` after
// `make ui`, or `npm run dev` in ui/ with the Vite proxy). That env var is the
// only override; the server never guesses a static dir from the working
// directory.
//
//go:embed all:static
var staticFiles embed.FS
