// Package aur talks to the Arch User Repository: the RPC interface for
// package metadata and search, and dependency resolution into a build
// order. Building happens in an Arch store (see the cli package).
package aur

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"

	"github.com/IgorCielniak/getod/internal/version"
)

// Base is the AUR web root.
var Base = "https://aur.archlinux.org"

// Package is one AUR package (RPC v5 fields).
type Package struct {
	Name         string   `json:"Name"`
	PackageBase  string   `json:"PackageBase"`
	Version      string   `json:"Version"`
	Description  string   `json:"Description"`
	URL          string   `json:"URL"`
	URLPath      string   `json:"URLPath"`
	Maintainer   string   `json:"Maintainer"`
	NumVotes     int      `json:"NumVotes"`
	Popularity   float64  `json:"Popularity"`
	OutOfDate    int64    `json:"OutOfDate"`
	LastModified int64    `json:"LastModified"`
	Depends      []string `json:"Depends"`
	MakeDepends  []string `json:"MakeDepends"`
	CheckDepends []string `json:"CheckDepends"`
	Provides     []string `json:"Provides"`
	Conflicts    []string `json:"Conflicts"`
	License      []string `json:"License"`
	Keywords     []string `json:"Keywords"`
}

// SnapshotURL is the package base's build files as a tarball.
func (p *Package) SnapshotURL() string {
	if p.URLPath != "" {
		return Base + p.URLPath
	}
	return Base + "/cgit/aur.git/snapshot/" + url.PathEscape(p.PackageBase) + ".tar.gz"
}

// PKGBUILDURL is the PKGBUILD as plain text (for review).
func PKGBUILDURL(base string) string {
	return Base + "/cgit/aur.git/plain/PKGBUILD?h=" + url.QueryEscape(base)
}

// Getter fetches a URL (fetch.Client.Get fits).
type Getter func(ctx context.Context, url string) ([]byte, error)

// Client queries the RPC interface.
type Client struct{ Get Getter }

type rpcReply struct {
	Type        string    `json:"type"`
	Error       string    `json:"error"`
	ResultCount int       `json:"resultcount"`
	Results     []Package `json:"results"`
}

func (c *Client) call(ctx context.Context, u string) ([]Package, error) {
	b, err := c.Get(ctx, u)
	if err != nil {
		return nil, err
	}
	var r rpcReply
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, fmt.Errorf("AUR: %w", err)
	}
	if r.Type == "error" {
		return nil, errors.New("AUR: " + r.Error)
	}
	return r.Results, nil
}

// Info returns the named packages (missing names are simply absent).
func (c *Client) Info(ctx context.Context, names []string) (map[string]*Package, error) {
	out := map[string]*Package{}
	for len(names) > 0 {
		n := min(len(names), 150) // keep the URL short
		q := url.Values{}
		for _, name := range names[:n] {
			q.Add("arg[]", name)
		}
		names = names[n:]
		res, err := c.call(ctx, Base+"/rpc/v5/info?"+q.Encode())
		if err != nil {
			return nil, err
		}
		for i := range res {
			out[res[i].Name] = &res[i]
		}
	}
	return out, nil
}

// Search searches by "name-desc" (default), "name" or "provides".
func (c *Client) Search(ctx context.Context, q, by string) ([]Package, error) {
	if by == "" {
		by = "name-desc"
	}
	res, err := c.call(ctx, Base+"/rpc/v5/search/"+url.PathEscape(q)+"?by="+url.QueryEscape(by))
	if err != nil {
		return nil, err
	}
	// an exact name first, then by votes (popularity decays and ranks a
	// new package with one vote above an established one)
	sort.SliceStable(res, func(i, j int) bool {
		if ei, ej := res[i].Name == q, res[j].Name == q; ei != ej {
			return ei
		}
		return res[i].NumVotes > res[j].NumVotes
	})
	return res, nil
}

// Repo answers whether the Arch repositories (or the store) satisfy a
// dependency.
type Repo func(c version.Constraint) bool

// Plan is what installing AUR packages takes.
type Plan struct {
	Build    [][]*Package // package bases in build order; each inner slice is one base
	RepoDeps []string     // repository packages needed to build and run them
	Explicit map[string]bool
	Missing  []string // dependencies found nowhere
}

// Resolve plans building targets: dependencies the repositories satisfy are
// repository dependencies, the rest are looked up in the AUR (by name, then
// by what packages provide), recursively.
func (c *Client) Resolve(ctx context.Context, targets []string, repo Repo, check bool) (*Plan, error) {
	plan := &Plan{Explicit: map[string]bool{}}
	byName := map[string]*Package{}
	repoSeen := map[string]bool{}
	var order []string // package names, dependencies first
	state := map[string]int{}
	var visit func(p *Package) error

	// fetch resolves names not yet known through the RPC
	fetch := func(names []string) error {
		var need []string
		for _, n := range names {
			if byName[n] == nil {
				need = append(need, n)
			}
		}
		if len(need) == 0 {
			return nil
		}
		got, err := c.Info(ctx, need)
		if err != nil {
			return err
		}
		for n, p := range got {
			byName[n] = p
		}
		return nil
	}
	if err := fetch(targets); err != nil {
		return nil, err
	}
	for _, t := range targets {
		if byName[t] == nil {
			return nil, fmt.Errorf("%s: not in the AUR", t)
		}
		plan.Explicit[t] = true
	}
	depsOf := func(p *Package) []string {
		d := append(append([]string{}, p.Depends...), p.MakeDepends...)
		if check {
			d = append(d, p.CheckDepends...)
		}
		return d
	}
	visit = func(p *Package) error {
		switch state[p.Name] {
		case 1:
			return fmt.Errorf("dependency cycle through %s", p.Name)
		case 2:
			return nil
		}
		state[p.Name] = 1
		var aurNeeded []version.Constraint
		for _, d := range depsOf(p) {
			cn := version.ParseAtom(d)
			if cn.Name == "" {
				continue
			}
			if repo(cn) {
				if !repoSeen[cn.Name] {
					repoSeen[cn.Name] = true
					plan.RepoDeps = append(plan.RepoDeps, cn.Name)
				}
				continue
			}
			aurNeeded = append(aurNeeded, cn)
		}
		var names []string
		for _, cn := range aurNeeded {
			names = append(names, cn.Name)
		}
		if err := fetch(names); err != nil {
			return err
		}
		for _, cn := range aurNeeded {
			dp := byName[cn.Name]
			if dp == nil { // maybe another AUR package provides it
				res, err := c.Search(ctx, cn.Name, "provides")
				if err == nil {
					for i := range res {
						if res[i].Name == cn.Name || providesName(&res[i], cn.Name) {
							if err := fetch([]string{res[i].Name}); err == nil {
								dp = byName[res[i].Name]
							}
							break
						}
					}
				}
			}
			if dp == nil {
				plan.Missing = append(plan.Missing, cn.Name+" (needed by "+p.Name+")")
				continue
			}
			if err := visit(dp); err != nil {
				return err
			}
		}
		state[p.Name] = 2
		order = append(order, p.Name)
		return nil
	}
	for _, t := range targets {
		if err := visit(byName[t]); err != nil {
			return nil, err
		}
	}
	// group by package base, keeping the first position of each base
	bases := map[string]int{}
	for _, n := range order {
		p := byName[n]
		if i, ok := bases[p.PackageBase]; ok {
			plan.Build[i] = append(plan.Build[i], p)
			continue
		}
		bases[p.PackageBase] = len(plan.Build)
		plan.Build = append(plan.Build, []*Package{p})
	}
	sort.Strings(plan.RepoDeps)
	return plan, nil
}

func providesName(p *Package, name string) bool {
	for _, pr := range p.Provides {
		if version.ParseAtom(pr).Name == name {
			return true
		}
	}
	return false
}
