// Package tmdb is a small client for The Movie Database (TMDB) API v3 with a
// configurable client-side rate limiter. It supports both v3 API keys and v4
// bearer tokens; the credential format is auto-detected.
package tmdb

// CollectionRef is the lightweight collection reference embedded in a movie.
type CollectionRef struct {
	ID   int64  `json:"id"`
	Name string `json:"name"`
}

// Genre is a TMDB genre.
type Genre struct {
	ID   int    `json:"id"`
	Name string `json:"name"`
}

type genreResponse struct {
	Genres []Genre `json:"genres"`
}

// Country is a production country reference.
type Country struct {
	Code string `json:"iso_3166_1"`
	Name string `json:"name"`
}

// Movie is a subset of the /movie/{id} response.
type Movie struct {
	PosterPath          string         `json:"poster_path"`
	ID                  int64          `json:"id"`
	Title               string         `json:"title"`
	IMDbID              string         `json:"imdb_id"`
	ReleaseDate         string         `json:"release_date"`
	VoteAverage         float64        `json:"vote_average"`
	Runtime             int            `json:"runtime"`
	OriginalLanguage    string         `json:"original_language"`
	ProductionCountries []Country      `json:"production_countries"`
	Genres              []Genre        `json:"genres"`
	BelongsToCollection *CollectionRef `json:"belongs_to_collection"`
	OriginalTitle       string         `json:"original_title"`
	Overview            string         `json:"overview"`
	Status              string         `json:"status"`
	VoteCount           int            `json:"vote_count"`
	Providers           Offers         `json:"watch/providers"`
	Releases            Releases       `json:"release_dates"`
}

// Offers lists where a title can be watched, per country. TMDB receives this
// data from JustWatch.
type Offers struct {
	Results map[string]RegionOffers `json:"results"`
}

// RegionOffers groups the providers of one country by kind of offer.
type RegionOffers struct {
	Flatrate []Provider `json:"flatrate"`
	Free     []Provider `json:"free"`
	Ads      []Provider `json:"ads"`
	Rent     []Provider `json:"rent"`
	Buy      []Provider `json:"buy"`
}

// Provider is a streaming service or shop.
type Provider struct {
	ID       int64  `json:"provider_id"`
	Name     string `json:"provider_name"`
	LogoPath string `json:"logo_path"`
	Priority int    `json:"display_priority"`
}

// Kinds of releases in Releases.
const (
	ReleaseTheatricalLimited = 2
	ReleaseTheatrical        = 3
	ReleaseDigital           = 4
	ReleasePhysical          = 5
)

// Releases lists the release dates of a movie per country.
type Releases struct {
	Results []struct {
		Region string `json:"iso_3166_1"`
		Dates  []struct {
			Type int    `json:"type"`
			Date string `json:"release_date"`
		} `json:"release_dates"`
	} `json:"results"`
}

// CollectionPart is a single entry within a collection.
type CollectionPart struct {
	ID          int64   `json:"id"`
	Title       string  `json:"title"`
	ReleaseDate string  `json:"release_date"`
	VoteAverage float64 `json:"vote_average"`
	PosterPath  string  `json:"poster_path"`
	Overview    string  `json:"overview"`
}

// Collection is a subset of the /collection/{id} response.
type Collection struct {
	ID         int64            `json:"id"`
	Name       string           `json:"name"`
	PosterPath string           `json:"poster_path"`
	Parts      []CollectionPart `json:"parts"`
}

// SeasonSummary is the per-season summary embedded in a TV show.
type SeasonSummary struct {
	ID           int64  `json:"id"`
	SeasonNumber int    `json:"season_number"`
	EpisodeCount int    `json:"episode_count"`
	Name         string `json:"name"`
	AirDate      string `json:"air_date"`
	PosterPath   string `json:"poster_path"`
}

// TVShow is a subset of the /tv/{id} response.
type TVShow struct {
	ID               int64           `json:"id"`
	Name             string          `json:"name"`
	NumberOfSeasons  int             `json:"number_of_seasons"`
	NumberOfEpisodes int             `json:"number_of_episodes"`
	VoteAverage      float64         `json:"vote_average"`
	PosterPath       string          `json:"poster_path"`
	FirstAirDate     string          `json:"first_air_date"`
	LastAirDate      string          `json:"last_air_date"`
	Status           string          `json:"status"`
	InProduction     bool            `json:"in_production"`
	NextEpisodeToAir *Episode        `json:"next_episode_to_air"`
	EpisodeRunTime   []int           `json:"episode_run_time"`
	OriginalLanguage string          `json:"original_language"`
	OriginCountry    []string        `json:"origin_country"`
	Genres           []Genre         `json:"genres"`
	Seasons          []SeasonSummary `json:"seasons"`
	OriginalName     string          `json:"original_name"`
	Overview         string          `json:"overview"`
	VoteCount        int             `json:"vote_count"`
	Providers        Offers          `json:"watch/providers"`
	ExternalIDs      struct {
		IMDbID string `json:"imdb_id"`
		TVDBID int64  `json:"tvdb_id"`
	} `json:"external_ids"`
}

// Episode is a subset of an episode in a season response. It also models the
// next_episode_to_air object of /tv/{id}, which carries a season number.
type Episode struct {
	ID            int64   `json:"id"`
	SeasonNumber  int     `json:"season_number"`
	EpisodeNumber int     `json:"episode_number"`
	Name          string  `json:"name"`
	AirDate       string  `json:"air_date"`
	Runtime       int     `json:"runtime"`
	VoteAverage   float64 `json:"vote_average"`
}

// Season is a subset of the /tv/{id}/season/{n} response.
type Season struct {
	SeasonNumber int       `json:"season_number"`
	Episodes     []Episode `json:"episodes"`
}

// MovieSearchResult is a single result from /search/movie.
type MovieSearchResult struct {
	ID          int64  `json:"id"`
	Title       string `json:"title"`
	ReleaseDate string `json:"release_date"`
}

// TVSearchResult is a single result from /search/tv.
type TVSearchResult struct {
	ID           int64  `json:"id"`
	Name         string `json:"name"`
	FirstAirDate string `json:"first_air_date"`
}

type movieSearchResponse struct {
	Results []MovieSearchResult `json:"results"`
}

type tvSearchResponse struct {
	Results []TVSearchResult `json:"results"`
}

// MediaResult is a unified result item from trending/recommendation endpoints,
// covering both movies and TV shows.
type MediaResult struct {
	ID           int64   `json:"id"`
	MediaType    string  `json:"media_type"`
	Title        string  `json:"title"`
	Name         string  `json:"name"`
	ReleaseDate  string  `json:"release_date"`
	FirstAirDate string  `json:"first_air_date"`
	VoteAverage  float64 `json:"vote_average"`
	VoteCount    int     `json:"vote_count"`
	Popularity   float64 `json:"popularity"`
	Overview     string  `json:"overview"`
	PosterPath   string  `json:"poster_path"`

	OriginalTitle string `json:"original_title"`
	OriginalName  string `json:"original_name"`
	GenreIDs      []int  `json:"genre_ids"`
}

type mediaResponse struct {
	Results []MediaResult `json:"results"`
}

// Page is one page of a long list. TMDB serves at most MaxPages of 20 titles.
type Page struct {
	Number       int           `json:"page"`
	TotalPages   int           `json:"total_pages"`
	TotalResults int           `json:"total_results"`
	Results      []MediaResult `json:"results"`
}

// MaxPages is the last page TMDB serves for a list.
const MaxPages = 500

// DisplayTitle returns the movie title or TV name.
func (m MediaResult) DisplayTitle() string {
	if m.Name != "" {
		return m.Name
	}
	return m.Title
}

// Date returns the first release, ISO 8601, if available.
func (m MediaResult) Date() string {
	if m.ReleaseDate != "" {
		return m.ReleaseDate
	}
	return m.FirstAirDate
}

// Original returns the title in the original language.
func (m MediaResult) Original() string {
	if m.OriginalName != "" {
		return m.OriginalName
	}
	return m.OriginalTitle
}

// Year returns the 4-digit release/first-air year, if available.
func (m MediaResult) Year() string {
	d := m.Date()
	if len(d) >= 4 {
		return d[:4]
	}
	return ""
}
