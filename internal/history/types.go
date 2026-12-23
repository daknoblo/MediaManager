package history

import "github.com/daknoblo/MediaManager/internal/store"

// What the user interface shows as it is stored.
type (
	Seen        = store.Seen
	ImportTitle = store.ImportTitle
	Candidate   = store.Candidate
	ServerLink  = store.ServerLink
)
