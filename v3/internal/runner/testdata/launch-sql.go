//go:build ignore

// launch-sql runs SQL statements for testdata/launch-factory.cjs through
// pgx, the driver the Coordinator itself uses, so the fixture needs no psql.
// Usage: go build -o sql launch-sql.go && ./sql URL STATEMENT...
package main

import (
	"context"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"
)

func main() {
	if len(os.Args) < 3 {
		fmt.Fprintln(os.Stderr, "usage: launch-sql URL STATEMENT...")
		os.Exit(2)
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for _, query := range os.Args[2:] {
		if _, err := conn.Exec(ctx, query); err != nil {
			conn.Close(ctx)
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	conn.Close(ctx)
}
