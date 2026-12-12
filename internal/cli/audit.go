package cli

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/IgorCielniak/lpm/internal/arch"
	"github.com/IgorCielniak/lpm/internal/archive"
	"github.com/IgorCielniak/lpm/internal/osv"
	"github.com/IgorCielniak/lpm/internal/sbom"
	"github.com/IgorCielniak/lpm/internal/store"
	"github.com/IgorCielniak/lpm/internal/ui"
)

func init() {
	register(&command{Name: "sbom", Dry: readOnly, Args: "[source...] [--format spdx|cyclonedx] [-o FILE]",
		Help: "Write a software bill of materials of installed packages\n\nSPDX 2.3 (default) or CycloneDX 1.5 JSON with name, version, supplier, license and package URL\n(pkg:deb/debian/…, pkg:apk/alpine/…, pkg:rpm/fedora/…, pkg:alpm/arch/…) of every package in the\ngiven stores (default: all stores, plus installed GitHub programs). -o writes to a file.",
		Run:  cmdSBOM})
	register(&command{Name: "audit", Dry: readOnly, Args: "[source...] [--json] [--fixable]",
		Help: "Check installed packages for known vulnerabilities (OSV.dev)\n\nCovers Debian, Ubuntu, Alpine and openSUSE stores; other distributions are reported as not covered.\nShows vulnerability ids, summaries and the fixed version, and whether the synced index already has\nthe fix (then `lpm upgrade` installs it). --fixable shows only vulnerabilities with a fix.\nExits with status 1 when vulnerabilities are found.",
		Run:  cmdAudit})
	register(&command{Name: "licenses", Dry: readOnly, Args: "[source...] [--json]",
		Help: "List the licenses of installed packages, with a count per license\n\nLicenses come from the package index; for Debian/Ubuntu packages from their machine-readable\n/usr/share/doc/<pkg>/copyright files.",
		Run:  cmdLicenses})
	valueFlags["format"] = true
	valueFlags["o"] = true
	valueFlags["output"] = true
}

// OSRelease reads a store's os-release into a map.
func OSRelease(root string) map[string]string {
	m := map[string]string{}
	for _, p := range []string{"etc/os-release", "usr/lib/os-release"} {
		f, err := openInRoot(root, p)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(f)
		for sc.Scan() {
			if k, v, ok := strings.Cut(sc.Text(), "="); ok {
				m[k] = strings.Trim(v, `"'`)
			}
		}
		f.Close()
		break
	}
	if v, err := readInRoot(root, "etc/alpine-release"); err == nil && m["VERSION_ID"] == "" {
		m["VERSION_ID"] = strings.TrimSpace(string(v))
	}
	return m
}

// openInRoot opens rel inside root, resolving symlinks against root rather
// than the host.
func openInRoot(root, rel string) (*os.File, error) {
	p, err := archive.ResolveAll(root, rel)
	if err != nil {
		return nil, err
	}
	return os.Open(p)
}

func readInRoot(root, rel string) ([]byte, error) {
	f, err := openInRoot(root, rel)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, 4<<20))
}

// purlDistro is the purl "distro" qualifier of a store.
func purlDistro(backend string, osr map[string]string) string {
	switch backend {
	case "deb":
		return osr["VERSION_CODENAME"]
	case "rpm", "apk":
		if osr["ID"] != "" && osr["VERSION_ID"] != "" {
			return osr["ID"] + "-" + osr["VERSION_ID"]
		}
	}
	return ""
}

// packageLicense returns a package's license and where it came from
// ("index" or "copyright").
func packageLicense(st *store.Store, i *store.Installed) (string, string) {
	if i.Pkg.License != "" {
		return i.Pkg.License, "index"
	}
	if st.Src.Backend != "deb" {
		return "", ""
	}
	f, err := openInRoot(st.Root, filepath.Join("usr/share/doc", i.Pkg.Name, "copyright"))
	if err != nil {
		return "", ""
	}
	defer f.Close()
	if names := sbom.DebCopyright(f); len(names) > 0 {
		return strings.Join(names, " AND "), "copyright"
	}
	return "", ""
}

func writeJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// ---------------------------------------------------------------- sbom

func cmdSBOM(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	doc := sbom.Doc{Name: "lpm", Tool: "lpm-" + Version}
	if len(stores) == 1 {
		doc.Name = "lpm-" + stores[0].Src.Name
	}
	for _, st := range stores {
		osr := OSRelease(st.Root)
		distro := purlDistro(st.Src.Backend, osr)
		for _, n := range st.Names() {
			i := st.State.Packages[n]
			lic, from := packageLicense(st, i)
			ar := i.Pkg.Arch
			if ar == "" {
				ar = st.Src.ArchName()
			}
			doc.Components = append(doc.Components, sbom.Component{
				Name: n, Version: i.Pkg.Version, Arch: ar, License: lic, LicenseText: from == "copyright", Supplier: sbom.Supplier(st.Src.Flavor), Store: st.Src.Name,
				PURL: sbom.PURL(st.Src.Backend, st.Src.Flavor, n, i.Pkg.Version, ar, distro)})
		}
	}
	if len(a.Opts.Pos) == 0 && a.Opts.Value("s", "source") == "" {
		keys := make([]string, 0, len(a.Global.Programs))
		for k := range a.Global.Programs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			pr := a.Global.Programs[k]
			c := sbom.Component{Name: k, Version: pr.Version, Store: "program", Arch: string(arch.Host())}
			if repo, ok := strings.CutPrefix(k, "github:"); ok {
				owner, name, _ := strings.Cut(repo, "/")
				c.Name, c.Supplier = repo, owner
				c.PURL = "pkg:github/" + strings.ToLower(owner) + "/" + strings.ToLower(name) + "@" + pr.Version
			}
			doc.Components = append(doc.Components, c)
		}
	}
	var b []byte
	switch f := strings.ToLower(a.Opts.Value("format")); f {
	case "", "spdx", "spdx-json":
		b, err = sbom.SPDX(doc)
	case "cyclonedx", "cdx", "cyclonedx-json":
		b, err = sbom.CycloneDX(doc)
	default:
		return fmt.Errorf("unknown format %q (spdx or cyclonedx)", f)
	}
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if out := a.Opts.Value("o", "output"); out != "" && out != "-" {
		if err := os.WriteFile(out, b, 0o644); err != nil {
			return err
		}
		ui.Info("wrote %d packages to %s", len(doc.Components), out)
		return nil
	}
	_, err = os.Stdout.Write(b)
	return err
}

// ---------------------------------------------------------------- licenses

type licenseRow struct {
	Source  string `json:"source"`
	Name    string `json:"name"`
	Version string `json:"version"`
	License string `json:"license"`
	From    string `json:"from,omitempty"` // index | copyright
}

func cmdLicenses(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	var rows []licenseRow
	count := map[string]int{}
	for _, st := range stores {
		for _, n := range st.Names() {
			i := st.State.Packages[n]
			lic, from := packageLicense(st, i)
			rows = append(rows, licenseRow{st.Src.Name, n, i.Pkg.Version, lic, from})
			names := licenseNames(lic)
			if len(names) == 0 {
				names = []string{"unknown"}
			}
			for _, l := range names {
				count[l]++
			}
		}
	}
	keys := make([]string, 0, len(count))
	for k := range count {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool {
		if count[keys[i]] != count[keys[j]] {
			return count[keys[i]] > count[keys[j]]
		}
		return keys[i] < keys[j]
	})
	if a.Opts.Bool("json") {
		type sum struct {
			License  string `json:"license"`
			Packages int    `json:"packages"`
		}
		out := struct {
			Packages []licenseRow `json:"packages"`
			Summary  []sum        `json:"summary"`
		}{Packages: rows, Summary: []sum{}}
		if out.Packages == nil {
			out.Packages = []licenseRow{}
		}
		for _, k := range keys {
			out.Summary = append(out.Summary, sum{k, count[k]})
		}
		return writeJSON(out)
	}
	if len(rows) == 0 {
		ui.Info("Nothing installed yet")
		return nil
	}
	w := ui.Table(os.Stdout)
	for _, r := range rows {
		lic := r.License
		if lic == "" {
			lic = ui.Dim("unknown")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", ui.Magenta(r.Source), ui.Bold(r.Name), ui.Dim(r.Version), lic)
	}
	w.Flush()
	fmt.Printf("\n%s\n", ui.Bold("Packages per license:"))
	w = ui.Table(os.Stdout)
	for _, k := range keys {
		fmt.Fprintf(w, "  %d\t%s\n", count[k], k)
	}
	return w.Flush()
}

// licenseNames splits a license expression into its license names.
func licenseNames(expr string) []string {
	f := strings.Fields(strings.NewReplacer("(", " ", ")", " ", ",", " ", ";", " ").Replace(expr))
	seen := map[string]bool{}
	var out []string
	for _, t := range f {
		switch strings.ToLower(t) {
		case "and", "or", "with", "&", "|":
			continue
		}
		if !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------- audit

type auditVuln struct {
	osv.Vuln
	FixAvailable bool `json:"fix_available"` // the synced index has a version >= Fixed
}

type auditPkg struct {
	Source    string      `json:"source"`
	Name      string      `json:"name"`
	Version   string      `json:"version"`
	Origin    string      `json:"source_package"` // name OSV knows it by
	Ecosystem string      `json:"ecosystem"`
	Available string      `json:"available,omitempty"` // newest version in the index, if newer
	Vulns     []auditVuln `json:"vulns"`
}

type auditStore struct {
	Source    string     `json:"source"`
	Ecosystem string     `json:"ecosystem,omitempty"`
	Covered   bool       `json:"covered"`
	Packages  int        `json:"packages_checked"`
	Affected  []auditPkg `json:"affected"`
	Error     string     `json:"error,omitempty"`
}

func cmdAudit(a *App) error {
	stores, err := a.existingStores()
	if err != nil {
		return err
	}
	client := &osv.Client{HTTP: a.Env.Fetch, CacheDir: filepath.Join(a.Cfg.Paths.Cache, "osv")}
	var report []auditStore
	total, fixable := 0, 0
	for _, st := range stores {
		osr := OSRelease(st.Root)
		eco := osv.Ecosystem(st.Src.Flavor, osr["VERSION_ID"], osr["VERSION"])
		rep := auditStore{Source: st.Src.Name, Ecosystem: eco, Covered: eco != "", Affected: []auditPkg{}}
		if eco == "" {
			report = append(report, rep)
			continue
		}
		// one query per (source package, version); binaries map back to it
		type key struct{ name, ver string }
		idx := map[key]int{}
		var qs []osv.Query
		users := map[key][]string{}
		for _, n := range st.Names() {
			i := st.State.Packages[n]
			if i.IsBuilt() {
				continue
			}
			k := key{osv.SourceName(st.Src.Flavor, n, i.Pkg.Origin), osv.SourceVersion(st.Src.Flavor, i.Pkg.Version)}
			if _, ok := idx[k]; !ok {
				idx[k] = len(qs)
				qs = append(qs, osv.Query{Name: k.name, Ecosystem: eco, Version: k.ver})
			}
			users[k] = append(users[k], n)
		}
		rep.Packages = len(st.State.Packages)
		if !ui.Quiet && !a.Opts.Bool("json") {
			ui.Info("%s: checking %d source packages against OSV (%s)", st.Src.Name, len(qs), eco)
		}
		res, err := client.Scan(a.Ctx, qs, st.Scheme.Compare)
		if err != nil {
			rep.Error = err.Error()
			report = append(report, rep)
			continue
		}
		ix, _ := a.Index(st.Src.Name)
		for _, r := range res {
			k := key{r.Query.Name, r.Query.Version}
			for _, n := range users[k] {
				i := st.State.Packages[n]
				ap := auditPkg{Source: st.Src.Name, Name: n, Version: i.Pkg.Version, Origin: k.name, Ecosystem: eco}
				newest := ""
				if ix != nil {
					if p := ix.Newest(n); p != nil && st.Scheme.Compare(p.Version, i.Pkg.Version) > 0 {
						ap.Available = p.Version
						newest = osv.SourceVersion(st.Src.Flavor, p.Version)
					}
				}
				for _, v := range r.Vulns {
					if a.Opts.Bool("fixable") && v.Fixed == "" {
						continue
					}
					av := auditVuln{Vuln: v}
					av.FixAvailable = v.Fixed != "" && newest != "" && st.Scheme.Compare(newest, v.Fixed) >= 0
					ap.Vulns = append(ap.Vulns, av)
					total++
					if av.FixAvailable {
						fixable++
					}
				}
				if len(ap.Vulns) > 0 {
					rep.Affected = append(rep.Affected, ap)
				}
			}
		}
		report = append(report, rep)
	}
	if a.Opts.Bool("json") {
		if report == nil {
			report = []auditStore{}
		}
		if err := writeJSON(report); err != nil {
			return err
		}
	} else {
		printAudit(report, total, fixable)
	}
	if total > 0 {
		return &ExitError{Code: 1}
	}
	return nil
}

func printAudit(report []auditStore, total, fixable int) {
	w := ui.Width()
	for _, rep := range report {
		switch {
		case !rep.Covered:
			fmt.Printf("%s %s\n", ui.Magenta(rep.Source), ui.Dim("not covered: OSV has no advisories for this distribution"))
			continue
		case rep.Error != "":
			fmt.Printf("%s %s\n", ui.Magenta(rep.Source), ui.Red("error: "+rep.Error))
			continue
		case len(rep.Affected) == 0:
			fmt.Printf("%s %s\n", ui.Magenta(rep.Source), ui.Green(fmt.Sprintf("no known vulnerabilities in %d packages (%s)", rep.Packages, rep.Ecosystem)))
			continue
		}
		fmt.Printf("%s %s\n", ui.Magenta(rep.Source), ui.Dim("("+rep.Ecosystem+")"))
		for _, p := range rep.Affected {
			src := ""
			if p.Origin != p.Name {
				src = ui.Dim(" (source " + p.Origin + ")")
			}
			fmt.Printf("  %s %s%s  %s\n", ui.Bold(p.Name), p.Version, src, ui.Yellow(fmt.Sprintf("%d vulnerabilit%s", len(p.Vulns), map[bool]string{true: "y", false: "ies"}[len(p.Vulns) == 1])))
			for _, v := range p.Vulns {
				sev := ""
				if v.Severity != "" && !strings.HasPrefix(v.Severity, "CVSS:") && v.Severity != "not yet assigned" {
					sev = " " + ui.Yellow(v.Severity)
				}
				fix := ui.Dim("no fix yet")
				if v.Fixed != "" {
					fix = "fixed in " + v.Fixed
					if v.FixAvailable {
						fix = ui.Green(fix + " (available: lpm upgrade " + p.Source + ":" + p.Name + ")")
					}
				}
				fmt.Printf("    %s%s  %s\n", ui.Red(v.ID), sev, fix)
				if v.Summary != "" {
					fmt.Printf("      %s\n", ui.Truncate(v.Summary, max(w-8, 20)))
				}
			}
		}
	}
	if total > 0 {
		fmt.Printf("\n%d vulnerabilities, %d fixed by available upgrades\n", total, fixable)
	}
}
