package db

import "testing"

func TestSetsMaxConns(t *testing.T) {
	for conn, want := range map[string]bool{
		"postgres://u:p@h/db?pool_max_conns=7":                   true,
		"postgresql://u:p@h/db?sslmode=disable&pool_max_conns=7": true,
		"postgres://u:pool_max_conns@h/db":                       false, // in the password
		"postgres://u:p@h/pool_max_conns?sslmode=disable":        false, // the database name
		"host=h user=u pool_max_conns=7":                         true,
		"host=h user=u password=pool_max_conns=1":                false,
		"host=h dbname=x":                                        false,
	} {
		if got := setsMaxConns(conn); got != want {
			t.Errorf("setsMaxConns(%q) = %v, want %v", conn, got, want)
		}
	}
}
