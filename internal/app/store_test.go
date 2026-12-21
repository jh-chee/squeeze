package app

import "testing"

func TestSQLiteURL(t *testing.T) {
	for path, want := range map[string]string{
		"/home/me/.config/squeeze/squeeze.db":            "file:///home/me/.config/squeeze/squeeze.db",
		"/tmp/my data/squeeze.db":                        "file:///tmp/my%20data/squeeze.db",
		`C:\Users\me\AppData\Roaming\squeeze\squeeze.db`: "file:///C:/Users/me/AppData/Roaming/squeeze/squeeze.db",
		`\\nas\share\squeeze\squeeze.db`:                 "file:////nas/share/squeeze/squeeze.db",
	} {
		if got := sqliteURL(path); got != want {
			t.Errorf("sqliteURL(%q) = %q, want %q", path, got, want)
		}
	}
}
