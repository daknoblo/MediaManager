package media

import (
	"fmt"
	"time"
)

// Genre is a TMDB genre in the configured language.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

// Title is a movie or series of the title model.
type Title struct {
	ID               int64
	Kind             string // MediaMovie or MediaSeries
	TMDBID           int64
	IMDbID           string
	TVDBID           int64 // series only
	Name             string
	OriginalName     string
	Year             int
	ReleaseDate      string // first release or first episode, ISO 8601
	LastAirDate      string
	Status           string
	InProduction     bool
	Poster           string
	Overview         string
	Runtime          int
	Rating           float64
	Votes            int
	Genres           []Genre
	OriginalLanguage string
	Country          string
	CollectionID     int64
	CollectionName   string
	NextEpisode      *Episode
	Monitored        bool
	Docs             bool   // a documentary; only known of own titles
	Language         string // language and region the metadata was requested for
	Region           string
	FetchedAt        time.Time // zero for placeholders
	ExpiresAt        time.Time

	Seasons  []Season
	Releases []Release
	Offers   []Offer
}

// Own reports whether a number stands for a title TMDB does not know, which a person has named.
// These are negative: nothing that asks for a number of TMDB takes them for one, and two of
// them are never the same title.
func Own(id int64) bool { return id < 0 }

// Key identifies the title across services.
func (t Title) Key() string { return Key(t.Kind, t.TMDBID) }

// Season is one season; Episodes is only filled where it was asked for.
type Season struct {
	ID           int64
	Number       int
	TMDBID       int64
	Name         string
	AirDate      string
	Poster       string
	EpisodeCount int
	Language     string
	FetchedAt    time.Time // zero until the episodes were loaded
	ExpiresAt    time.Time
	Episodes     []Episode
}

// Episode is one episode.
type Episode struct {
	Season  int     `json:"season"`
	Number  int     `json:"number"`
	TMDBID  int64   `json:"tmdbId,omitempty"`
	Name    string  `json:"name,omitempty"`
	AirDate string  `json:"airDate,omitempty"`
	Runtime int     `json:"runtime,omitempty"`
	Rating  float64 `json:"rating,omitempty"`
}

// Collection is a series of movies.
type Collection struct {
	TMDBID    int64
	Name      string
	Poster    string
	Language  string
	FetchedAt time.Time
	ExpiresAt time.Time
	Parts     []Title
}

// Kinds of releases in the configured region.
const (
	ReleaseCinema   = "cinema"
	ReleaseDigital  = "digital"
	ReleasePhysical = "physical"
)

// Release is the first date of one kind of release.
type Release struct {
	Kind string
	Date string
}

// Kinds of offers of a provider.
const (
	OfferFlatrate = "flatrate"
	OfferFree     = "free"
	OfferAds      = "ads"
	OfferRent     = "rent"
	OfferBuy      = "buy"
)

// Offer says that a provider has a title in the configured region.
type Offer struct {
	ProviderID int64
	Kind       string
}

// Account is a user of a media server.
type Account struct{ ID, Name string }

// Watched is a movie or an episode somebody has watched on a media server.
type Watched struct {
	ItemID string // of the movie or series on the server
	Season int    // 0 for movies and specials
	Number int    // 0 for movies
	Date   string // ISO 8601, empty if unknown
}

// TitlePath is the address of a title's page.
func TitlePath(kind string, id int64) string {
	if Own(id) {
		return fmt.Sprintf("/title/own/%d", -id)
	}
	path := "movie"
	if kind == MediaSeries || kind == Series || kind == "tv" {
		path = "tv"
	}
	return fmt.Sprintf("/title/%s/%d", path, id)
}
