package foundry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// refresh runs one discovery. The previous snapshot is only a fallback for
// accounts that cannot be read now; the identity's trust in an inference
// endpoint always follows the result of the latest refresh. A concurrent newer
// refresh supersedes this call rather than restoring stale trust.
func (c *Client) refresh(ctx context.Context, previous Snapshot, group bool) (snapshot Snapshot, err error) {
	if c == nil || c.httpClient == nil {
		return Snapshot{}, errors.New("the Azure client is not initialised")
	}
	if ctx == nil {
		return Snapshot{}, errors.New("discovery requires a context")
	}
	c.mu.Lock()
	c.generation++
	generation := c.generation
	c.mu.Unlock()
	// A failed refresh leaves no endpoint trusted, even if an earlier one was.
	defer func() {
		if err != nil {
			c.mu.Lock()
			if c.generation == generation {
				c.endpoints = nil
			}
			c.mu.Unlock()
		}
	}()

	caller := ctx
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()

	known := c.knownAccounts(previous)
	var warnings []Warning
	anchor, err := c.discoverAccountWithin(ctx, c.resourceID)
	if err != nil {
		cached, ok := known[strings.ToLower(c.resourceID)]
		if !ok || caller.Err() != nil {
			return Snapshot{}, err
		}
		anchor = cached
		warnings = append(warnings, accountWarning(cached.Name, err, true))
	}
	accounts := []Account{anchor}
	if group {
		var more []Account
		more, warnings = c.discoverGroup(ctx, known, warnings)
		accounts = append(accounts, more...)
	}
	if err := caller.Err(); err != nil {
		return Snapshot{}, safeError(caller, err, "Azure discovery")
	}
	if ctx.Err() != nil {
		warnings = append(warnings, Warning{Code: WarnTimeout,
			Message: "Azure discovery stopped at its time limit; some accounts may be missing or outdated"})
	}

	endpoints := make(map[string]bool, len(accounts))
	for _, a := range accounts {
		endpoints[a.Endpoint] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.generation != generation {
		return Snapshot{}, errors.New("the Azure discovery was superseded by a newer refresh")
	}
	c.endpoints = endpoints
	return assemble(c.resourceID, accounts, warnings), nil
}

// assemble builds the snapshot: the anchor first, then the other accounts by
// name, and one flat deployment list in which every entry names its account.
func assemble(anchorID string, accounts []Account, warnings []Warning) Snapshot {
	sort.SliceStable(accounts, func(i, j int) bool {
		if accounts[i].Anchor != accounts[j].Anchor {
			return accounts[i].Anchor
		}
		return strings.ToLower(accounts[i].Name) < strings.ToLower(accounts[j].Name)
	})
	snapshot := Snapshot{ResourceID: anchorID, Accounts: accounts, Warnings: warnings,
		Deployments: make([]Deployment, 0), RefreshedAt: time.Now().UTC()}
	for _, a := range accounts {
		if a.Anchor {
			snapshot.Endpoint = a.Endpoint
		}
		snapshot.Deployments = append(snapshot.Deployments, a.Deployments...)
	}
	sort.SliceStable(snapshot.Deployments, func(i, j int) bool {
		a, b := snapshot.Deployments[i], snapshot.Deployments[j]
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return strings.ToLower(a.Account) < strings.ToLower(b.Account)
	})
	return snapshot
}

// knownAccounts indexes the previous accounts that still belong to this
// client's resource group, so a stored snapshot can never inject a foreign ID.
func (c *Client) knownAccounts(previous Snapshot) map[string]Account {
	known := make(map[string]Account, len(previous.Accounts))
	for _, a := range previous.Accounts {
		if sameGroup(c.resourceID, a.ResourceID) && a.Endpoint != "" {
			a.Anchor = strings.EqualFold(a.ResourceID, c.resourceID)
			known[strings.ToLower(a.ResourceID)] = a
		}
	}
	return known
}

// discoverAccountWithin reads one account within its own time limit.
func (c *Client) discoverAccountWithin(ctx context.Context, id string) (Account, error) {
	ctx, cancel := context.WithTimeout(ctx, accountTimeout)
	defer cancel()
	return c.discoverAccount(ctx, id)
}

// accountWarning describes a failed account read. A stale account keeps its
// last known deployments.
func accountWarning(name string, err error, stale bool) Warning {
	if stale {
		return Warning{Code: WarnAccountStale, Account: name,
			Message: fmt.Sprintf("%s could not be read (%v); its last known deployments are shown", name, err)}
	}
	return Warning{Code: WarnAccountFailed, Account: name,
		Message: fmt.Sprintf("%s could not be read (%v)", name, err)}
}

// discoverGroup reads every other OpenAI or AI Services account of the group.
// Any failure only adds a warning: an account that cannot be read keeps its
// previous result, and an unreadable group keeps the previous accounts.
func (c *Client) discoverGroup(ctx context.Context, known map[string]Account, warnings []Warning) ([]Account, []Warning) {
	var accounts []Account
	ids, err := c.groupAccounts(ctx)
	if err != nil {
		code := WarnGroupFailed
		var status statusError
		if errors.As(err, &status) && (status.status == http.StatusUnauthorized || status.status == http.StatusForbidden) {
			code = WarnGroupDenied
		}
		warnings = append(warnings, Warning{Code: code, Message: fmt.Sprintf(
			"the resource group's accounts could not be listed (%v); the configured and previously discovered accounts remain available", err)})
		for _, a := range known {
			if !a.Anchor {
				accounts = append(accounts, a)
			}
		}
		return accounts, warnings
	}

	type result struct {
		account Account
		err     error
	}
	results := make([]result, len(ids))
	jobs := make(chan int, len(ids))
	for i := range ids {
		jobs <- i
	}
	close(jobs)
	var workers sync.WaitGroup
	for range min(maxParallelAccounts, len(ids)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range jobs {
				if err := ctx.Err(); err != nil {
					results[i].err = safeError(ctx, err, "Azure discovery")
					continue
				}
				results[i].account, results[i].err = c.discoverAccountWithin(ctx, ids[i])
			}
		}()
	}
	workers.Wait()

	for i, r := range results {
		if r.err == nil {
			accounts = append(accounts, r.account)
			continue
		}
		parts := strings.Split(ids[i], "/")
		name := parts[len(parts)-1]
		if cached, ok := known[strings.ToLower(ids[i])]; ok {
			accounts = append(accounts, cached)
			warnings = append(warnings, accountWarning(name, r.err, true))
			continue
		}
		warnings = append(warnings, accountWarning(name, r.err, false))
	}
	return accounts, warnings
}

// groupAccounts lists the OpenAI and AI Services accounts of the configured
// resource group, excluding the anchor. Accounts of other kinds, such as
// Document Intelligence, are ignored.
func (c *Client) groupAccounts(ctx context.Context) ([]string, error) {
	path := strings.Join(strings.Split(c.resourceID, "/")[:5], "/") + "/providers/Microsoft.CognitiveServices/accounts"
	next := c.resourceURL(path)
	budget := int64(maxCatalogBytes)
	seenPages, seenIDs := map[string]bool{}, map[string]bool{}
	var ids []string
	for page := 0; next != ""; page++ {
		if page >= maxPages || seenPages[next] {
			return nil, errors.New("the Azure account list is too long or repeats pages")
		}
		seenPages[next] = true
		var response struct {
			Value *[]struct {
				ID   string `json:"id"`
				Kind string `json:"kind"`
			} `json:"value"`
			NextLink string `json:"nextLink"`
		}
		if err := c.getJSON(ctx, next, &response, &budget); err != nil {
			return nil, err
		}
		if response.Value == nil || len(seenIDs)+len(*response.Value) > maxAccounts {
			return nil, errors.New("the Azure account list is missing or exceeds the supported size")
		}
		for _, a := range *response.Value {
			key := strings.ToLower(a.ID)
			if !sameGroup(c.resourceID, a.ID) || seenIDs[key] {
				return nil, errors.New("the Azure account list contains a foreign or duplicate resource")
			}
			seenIDs[key] = true
			isChat := strings.EqualFold(a.Kind, "OpenAI") || strings.EqualFold(a.Kind, "AIServices")
			if isChat && !strings.EqualFold(a.ID, c.resourceID) {
				ids = append(ids, a.ID)
			}
		}
		if response.NextLink == "" {
			break
		}
		resolved, err := c.paginationURL(next, response.NextLink, path)
		if err != nil {
			return nil, err
		}
		next = resolved
	}
	sort.Strings(ids)
	return ids, nil
}
