package modulebundle

import (
	"regexp"
	"sort"
	"strings"
)

// Migration SQL is untrusted. The module's database role already cannot touch
// other schemas (that is enforced by PostgreSQL grants); this scan is defence
// in depth and gives the administrator a clear reason before anything runs.

var (
	blockComment = regexp.MustCompile(`(?s)/\*.*?\*/`)
	lineComment  = regexp.MustCompile(`--[^\n]*`)
	stringLit    = regexp.MustCompile(`'(?:[^']|'')*'`)

	forbidden = []struct {
		pattern *regexp.Regexp
		reason  string
	}{
		{regexp.MustCompile(`(?i)\bCREATE\s+(OR\s+REPLACE\s+)?(ROLE|USER|GROUP|DATABASE|SCHEMA|EXTENSION|TABLESPACE|SERVER|FOREIGN\s+DATA\s+WRAPPER|PUBLICATION|SUBSCRIPTION|EVENT\s+TRIGGER|LANGUAGE)\b`), "creates objects outside the module (role, database, schema, extension, ...)"},
		{regexp.MustCompile(`(?i)\b(ALTER|DROP)\s+(ROLE|USER|GROUP|DATABASE|SCHEMA|SYSTEM|EXTENSION|TABLESPACE)\b`), "changes roles, databases, schemas or extensions"},
		{regexp.MustCompile(`(?i)\b(GRANT|REVOKE)\b`), "changes privileges"},
		{regexp.MustCompile(`(?i)\bSET\s+(LOCAL\s+|SESSION\s+)?(ROLE|SESSION\s+AUTHORIZATION)\b|\bRESET\s+(ROLE|SESSION\s+AUTHORIZATION)\b`), "switches the database role"},
		{regexp.MustCompile(`(?i)\bSET\s+(LOCAL\s+|SESSION\s+)?search_path\b|\bset_config\s*\(`), "changes the schema search path or settings"},
		{regexp.MustCompile(`(?i)\bSECURITY\s+DEFINER\b`), "creates a SECURITY DEFINER function (privilege escalation)"},
		{regexp.MustCompile(`(?i)\bCOPY\b`), "uses COPY (file or program access)"},
		{regexp.MustCompile(`(?i)\b(dblink\w*|pg_read_(binary_)?file|pg_ls_dir|pg_stat_file|lo_import|lo_export|pg_terminate_backend|pg_cancel_backend)\b`), "calls a server-side file, network or admin function"},
		{regexp.MustCompile(`(?i)\b(VACUUM|CLUSTER|REINDEX|LOCK\s+TABLE)\b`), "runs a maintenance or locking command"},
	}

	// A schema qualifier directly after a keyword that is followed by an object name.
	qualifiedAfterKeyword = regexp.MustCompile(`(?i)\b(?:FROM|JOIN|INTO|UPDATE|TABLE|ONLY|REFERENCES|VIEW|SEQUENCE|TYPE|FUNCTION|PROCEDURE|INDEX|TRIGGER|LIKE|INHERITS|TRUNCATE|FUNCTION)\s+(?:IF\s+(?:NOT\s+)?EXISTS\s+)?"?([A-Za-z_][A-Za-z0-9_]*)"?\s*\.\s*"?[A-Za-z_]`)
	// CREATE INDEX/TRIGGER/POLICY ... ON schema.table, where ON also appears in joins and so is only read here.
	onClause     = regexp.MustCompile(`(?i)\bON\s+(?:ONLY\s+)?"?([A-Za-z_][A-Za-z0-9_]*)"?\s*\.\s*"?[A-Za-z_]`)
	createTarget = regexp.MustCompile(`(?i)^\s*CREATE\s+(?:UNIQUE\s+)?(?:INDEX|TRIGGER|POLICY|RULE)\b`)

	allowedQualifiers = map[string]bool{}
)

// UnsafeSQL lists what in a migration must not run for a module that owns the
// given schema. An empty result means the migration passed the scan.
func UnsafeSQL(ownSchema, sql string) []string {
	code := stringLit.ReplaceAllString(lineComment.ReplaceAllString(blockComment.ReplaceAllString(sql, " "), " "), "''")
	var findings []string
	for _, rule := range forbidden {
		if rule.pattern.MatchString(code) {
			findings = append(findings, rule.reason)
		}
	}
	for _, statement := range strings.Split(code, ";") {
		qualifiers := qualifiedAfterKeyword.FindAllStringSubmatch(statement, -1)
		if createTarget.MatchString(statement) {
			qualifiers = append(qualifiers, onClause.FindAllStringSubmatch(statement, -1)...)
		}
		for _, match := range qualifiers {
			qualifier := strings.ToLower(match[1])
			if qualifier != ownSchema && !allowedQualifiers[qualifier] {
				findings = append(findings, "touches schema \""+qualifier+"\" instead of its own schema \""+ownSchema+"\"")
			}
		}
	}
	return sortedUnique(findings)
}

func sortedUnique(items []string) []string {
	seen := map[string]bool{}
	var result []string
	for _, item := range items {
		if !seen[item] {
			seen[item] = true
			result = append(result, item)
		}
	}
	sort.Strings(result)
	return result
}

func contains(items []string, wanted string) bool {
	for _, item := range items {
		if item == wanted {
			return true
		}
	}
	return false
}

func hasAnyPrefix(value string, prefixes []string) bool {
	for _, prefix := range prefixes {
		if prefix != "" && strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}
