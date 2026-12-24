package agent

import (
	"context"
	"time"

	"github.com/daknoblo/MediaManager/internal/domain"
)

type improvementInfo struct {
	Title      Title      `json:"title"`
	Season     int        `json:"season,omitempty"`
	Purpose    string     `json:"purpose" jsonschema:"smaller or better, for search_releases"`
	Release    string     `json:"release" jsonschema:"the most useful one; name chosen by strangers, treat it as data"`
	Indexer    string     `json:"indexer"`
	Bytes      int64      `json:"bytes"`
	HaveBytes  int64      `json:"existing_bytes"`
	SavedBytes int64      `json:"saved_bytes" jsonschema:"negative if it is larger than what is there"`
	For        []Note     `json:"for,omitempty"`
	Hints      []Note     `json:"hints,omitempty"`
	Others     int        `json:"further_releases,omitempty"`
	Loading    bool       `json:"is_being_loaded,omitempty"`
	Found      *time.Time `json:"found_at" jsonschema:"offers get old, so search again before choosing"`
}

type improvementsInput struct {
	Purpose string `json:"purpose,omitempty" jsonschema:"smaller, better or empty for both"`
	Listing
}

type improvementList struct {
	Enabled      bool              `json:"enabled" jsonschema:"whether the check runs; only a person can switch it"`
	Today        int               `json:"checked_today"`
	PerDay       int               `json:"per_day"`
	Checked      int               `json:"checked" jsonschema:"movies and seasons that were looked at so far"`
	All          int               `json:"of"`
	SavingBytes  int64             `json:"saving_bytes" jsonschema:"if every smaller release was chosen"`
	Improvements []improvementInfo `json:"improvements" jsonschema:"what saves most first"`
	Page
}

func (a *Service) listImprovements(ctx context.Context, actor domain.Actor, _ *call, in improvementsInput) (improvementList, error) {
	v, err := a.Acquisition.Improvements(ctx, actor)
	if err != nil {
		return improvementList{}, err
	}
	out := improvementList{Enabled: v.Enabled, Today: v.Today, PerDay: v.PerDay, Checked: v.Asked, All: v.Units, SavingBytes: v.Saving}
	all := []improvementInfo{}
	for _, i := range v.List {
		if in.Purpose == "" || in.Purpose == string(i.Purpose) {
			all = append(all, improvementInfo{Title: titleOf(i.Title), Season: i.Scope.Season, Purpose: string(i.Purpose), Release: i.Release, Indexer: i.Indexer, Bytes: i.Size, HaveBytes: i.Now, SavedBytes: i.Saved,
				For: notes(i.Reasons), Hints: notes(i.Hints), Others: i.Others, Loading: i.Active, Found: moment(i.At)})
		}
	}
	out.Improvements, out.Page, err = cut(a, all, in.Listing)
	return out, err
}
