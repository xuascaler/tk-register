// Operator-only AGY audit maintenance. It has no HTTP endpoint or supplier client.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	mysql "github.com/go-sql-driver/mysql"
	"goapi-tk-register/server/internal/core"
)

func main() {
	apply := flag.Bool("apply", false, "Append missing historical audit snapshots; default is read-only validation")
	expectedDatabase := flag.String("expect-database", "", "Required target database name")
	flag.Parse()
	config, err := mysql.ParseDSN(os.Getenv("TK_REGISTER_SQL_DSN"))
	if flag.NArg() != 0 || err != nil || *expectedDatabase == "" || config.DBName != *expectedDatabase || os.Getenv("TK_REGISTER_SQL_DRIVER") != "mysql" {
		fmt.Fprintln(os.Stderr, "AGY audit maintenance refused: unexpected database configuration or arguments.")
		os.Exit(2)
	}
	store, err := core.OpenAGYAuditMaintenance("mysql", os.Getenv("TK_REGISTER_SQL_DSN"), os.Getenv("TK_REGISTER_ENCRYPTION_KEY"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "AGY audit maintenance could not open the configured database.")
		os.Exit(1)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	result, err := store.BackfillAGYSubmissionAudits(ctx, !*apply)
	if err != nil {
		// This method returns only sanitized reasons and submission IDs, never
		// database errors, DSNs, decrypted data or SQL statements.
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(result); err != nil {
		os.Exit(1)
	}
}
