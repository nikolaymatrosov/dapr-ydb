package ydbstate

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/dapr/components-contrib/state"

	"github.com/nikolaymatrosov/dapr-ydb/internal/ydbconfig"
)

const defaultTableName = "dapr_state"

// tableNamePattern accepts plain identifiers plus the path-like names YDB allows
// (directories via '/', dashes, dots). It exists to keep the manifest-supplied
// name inert inside the backtick-quoted YQL identifier that queries.go builds,
// so backticks and other metacharacters are rejected outright.
var tableNamePattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_./-]*$`)

// storeMetadata is the parsed, validated configuration for the YDB state store:
// the shared connection/auth config (constitution Principle V: manifest-only)
// plus the state-store-specific table name.
type storeMetadata struct {
	ydbconfig.Config
	TableName string
}

// parseAndValidateMetadata delegates connection/auth parsing to the shared
// ydbconfig package, then layers on the state-store-specific tableName. It
// returns a field-named error on any missing or invalid value and never panics.
func parseAndValidateMetadata(meta state.Metadata) (storeMetadata, error) {
	cfg, err := ydbconfig.Parse(meta.Properties)
	if err != nil {
		return storeMetadata{}, err
	}

	m := storeMetadata{Config: cfg, TableName: defaultTableName}
	if v := strings.TrimSpace(meta.Properties["tableName"]); v != "" {
		m.TableName = v
	}
	if !tableNamePattern.MatchString(m.TableName) {
		return storeMetadata{}, fmt.Errorf("invalid metadata field 'tableName': %q (allowed: letters, digits, '_', '.', '-', '/'; must not start with '-' or '/')", m.TableName)
	}
	return m, nil
}
