package pkg

// AddLocal makes p (a package file from disk, not in the repository) visible
// to Lookup, Newest and Providers of this in-memory index, ahead of the
// repository's packages of the same name, so the solver can plan it like any
// other package. Nothing is written to disk.
func (ix *Index) AddLocal(p *Package) {
	named := append([]*Package{p}, ix.Lookup(p.Name)...)
	keys := p.ProvideKeys()
	provs := make([][]*Package, len(keys))
	for i, k := range keys {
		provs[i] = append([]*Package{p}, ix.Providers(k)...)
	}
	if ix.view != nil {
		ix.lazyMu.Lock()
		defer ix.lazyMu.Unlock()
		ix.lazyName[p.Name] = named // Lookup created the maps
		if ix.lazyProv == nil {
			ix.lazyProv = map[string][]*Package{}
		}
		for i, k := range keys {
			ix.lazyProv[k] = provs[i]
		}
		return
	}
	ix.byName[p.Name] = named
	for i, k := range keys {
		ix.byProvide[k] = provs[i]
	}
}
