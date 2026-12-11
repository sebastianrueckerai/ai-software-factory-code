package forgetest

import "time"

// AddPackageAt publishes a version of the package name under owner as
// created at at, which a package list shows and a sweep by age reads.
func (f *Forgejo) AddPackageAt(owner, typ, name, version string, at time.Time) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.packages == nil {
		f.packages = map[string][]Package{}
	}
	f.packages[owner] = append(f.packages[owner], Package{Type: typ, Name: name, Version: version, CreatedAt: at})
}
