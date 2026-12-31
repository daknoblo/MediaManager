package domain

import "errors"

// ImportState is the progress of an imported file.
type ImportState string

const (
	ImportMatching ImportState = "matching" // titles are being looked up
	ImportReady    ImportState = "ready"    // waits for the person to accept it
	ImportDone     ImportState = "done"
)

// ErrImportOpen reports a file that has to be accepted or discarded first.
var ErrImportOpen = errors.New("another import is still open")

// MatchState says whether it is known what an imported title is.
type MatchState string

const (
	MatchNew     MatchState = "new"
	MatchFound   MatchState = "matched"
	MatchReview  MatchState = "review"
	MatchIgnored MatchState = "ignored"
)

// Rating is what a person thinks of a title.
type Rating int

const (
	RatingNone     Rating = 0
	RatingDislike  Rating = -1
	RatingLike     Rating = 1
	RatingFavorite Rating = 2
)

// Valid reports whether r is one of the known ratings.
func (r Rating) Valid() bool {
	return r == RatingNone || r == RatingDislike || r == RatingLike || r == RatingFavorite
}

// WishState is the state of a wish.
type WishState string

const (
	WishOpen      WishState = "open"
	WishApproved  WishState = "approved"
	WishRejected  WishState = "rejected"
	WishWithdrawn WishState = "withdrawn"
	WishFulfilled WishState = "fulfilled" // it was there before anybody decided
)
