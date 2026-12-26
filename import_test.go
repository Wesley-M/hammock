package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/syndtr/goleveldb/leveldb"
)

// A synthetic browser profile with sign-ins for our services and for sites
// that must never be copied.
func fakeBrowserData(t *testing.T) string {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "Local State"), []byte(`{"os_crypt":{"encrypted_key":"KEY"},"profile":{"last_used":"Profile 1","info_cache":{"Profile 1":{"name":"Home"},"Default":{"name":"Work"}}},"other":"x"}`), 0o600)
	for _, prof := range []string{"Default", "Profile 1"} {
		os.MkdirAll(filepath.Join(dir, prof, "Network"), 0o700)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "Profile 1", "Network", "Cookies"))
	if err != nil {
		t.Fatal(err)
	}
	db.Exec(`CREATE TABLE cookies(host_key TEXT NOT NULL, name TEXT NOT NULL, encrypted_value BLOB NOT NULL)`)
	for _, host := range []string{".netflix.com", "www.netflix.com", ".disneyplus.com", ".google.com", "mail.google.com", "notnetflix.com", "netflix.com.evil.example"} {
		db.Exec(`INSERT INTO cookies VALUES(?, 'sid', x'00')`, host)
	}
	db.Close()
	ls, err := leveldb.OpenFile(filepath.Join(dir, "Profile 1", "Local Storage", "leveldb"), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"VERSION", "META:https://www.disneyplus.com", "_https://www.disneyplus.com\x00\x01token",
		"META:https://mail.google.com", "_https://mail.google.com\x00\x01secret", "_https://ads.example^0https://disneyplus.com\x00\x01x"} {
		ls.Put([]byte(k), []byte("v"), nil)
	}
	ls.Close()
	return dir
}

func TestImportCopiesOnlyTheServices(t *testing.T) {
	src := fakeBrowserData(t)
	t.Setenv("HAMMOCK_CHROME_DATA", src)
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	cfg := loadConfig()
	os.MkdirAll(cfg.ProfileDir, 0o700)
	os.WriteFile(filepath.Join(cfg.ProfileDir, "old"), nil, 0o600)
	rules, _ := parseRules(embeddedRules)

	res, err := importSignIns(cfg, rules, "")
	if err != nil {
		t.Fatal(err)
	}
	if res.Profile != "Home" {
		t.Errorf("should use the last used profile, got %q", res.Profile)
	}
	got := map[string]ImportedService{}
	for _, s := range res.Services {
		got[s.Name] = s
	}
	if got["Netflix"].Cookies != 2 || got["Disney+"].Cookies != 1 || got["Disney+"].Stored != 1 || got["HBO Max"].Cookies != 0 {
		t.Errorf("counts %+v", res.Services)
	}
	if _, ok := got["YouTube"]; ok {
		t.Error("YouTube signs in with its TV code and must not be imported")
	}

	db, _ := sql.Open("sqlite", filepath.Join(cfg.ProfileDir, "Default", "Network", "Cookies"))
	defer db.Close()
	var n int
	db.QueryRow(`SELECT count(*) FROM cookies`).Scan(&n)
	if n != 3 {
		t.Errorf("%d cookies copied, want only the 3 that belong to the services", n)
	}
	ls, err := leveldb.OpenFile(filepath.Join(cfg.ProfileDir, "Default", "Local Storage", "leveldb"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Close()
	keys := 0
	it := ls.NewIterator(nil, nil)
	for it.Next() {
		keys++
	}
	if has, _ := ls.Has([]byte("_https://mail.google.com\x00\x01secret"), nil); has || keys != 3 {
		t.Errorf("local storage should hold VERSION and the two Disney+ keys only, has %d", keys)
	}
	if b, _ := os.ReadFile(filepath.Join(cfg.ProfileDir, "Local State")); string(b) != `{"os_crypt":{"encrypted_key":"KEY"}}` {
		t.Errorf("Local State should carry only the cookie key, got %s", b)
	}
	if _, err := os.Stat(filepath.Join(cfg.ProfileDir, "old")); err == nil {
		t.Error("the old Hammock profile should have been replaced")
	}
}

func TestImportWithNoBrowserProfile(t *testing.T) {
	t.Setenv("HAMMOCK_CHROME_DATA", t.TempDir())
	t.Setenv("HAMMOCK_DATA", t.TempDir())
	rules, _ := parseRules(embeddedRules)
	if _, err := importSignIns(loadConfig(), rules, ""); err == nil {
		t.Error("expected an error")
	}
}
