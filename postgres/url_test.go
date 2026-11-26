package postgres

import (
	"net"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionURLEscapesValues(t *testing.T) {
	t.Parallel()

	tests := []struct {
		host, user, password, database string
		port                           int
	}{
		{host: "127.0.0.1", port: 5432, user: "postgres", password: "password1", database: "testdb"},
		{host: "::1", port: 54321, user: "user name", password: "p@ss:w/rd?#%' x", database: "db/name?x"},
		{host: "docker", port: 1, user: "u@ser:x", password: `back\slash`, database: "db name"},
	}
	for _, test := range tests {
		addr := net.JoinHostPort(test.host, strconv.Itoa(test.port))
		connURL := connectionURL(addr, test.user, test.password, test.database)
		require.True(t, strings.HasPrefix(connURL, "postgres://"), connURL)
		parsedURL, err := url.Parse(connURL)
		require.NoError(t, err, connURL)
		require.Equal(t, test.host, parsedURL.Hostname(), connURL)
		require.Equal(t, strconv.Itoa(test.port), parsedURL.Port(), connURL)
		require.Equal(t, test.user, parsedURL.User.Username(), connURL)
		password, _ := parsedURL.User.Password()
		require.Equal(t, test.password, password, connURL)
		require.Equal(t, "/"+test.database, parsedURL.Path, connURL)
		require.Equal(t, "sslmode=disable", parsedURL.RawQuery, connURL)
	}
	require.Equal(
		t,
		"postgres://postgres:password1@127.0.0.1:54321/testdb?sslmode=disable",
		connectionURL("127.0.0.1:54321", "postgres", "password1", "testdb"),
	)
}
