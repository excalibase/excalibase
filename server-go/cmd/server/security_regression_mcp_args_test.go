package main

// mcpValidArguments are the arguments, beyond project_id, that get a tool
// past its own input checks and on to the route it calls. Without them a tool
// stops at validation for every caller, and the walk would prove nothing about
// who may call it.
var mcpValidArguments = map[string]map[string]any{
	"connect_app_repo":            {"repository": "acme/web", "root_dir": ".", "dockerfile_path": "Dockerfile", "build_args": map[string]any{}},
	"connect_site_repo":           {"repository": "acme/site", "build_env": map[string]any{}},
	"apply_migration":             {"name": "add_notes", "sql": "create table notes (id int)"},
	"check_schema_change":         {"changes": []any{map[string]any{"op": "drop_column", "table": "orders", "column": "total"}}},
	"create_storage_bucket":       {"name": "uploads"},
	"deploy_function":             {"id": "fn", "files": []any{map[string]any{"path": "index.ts", "content": "export default () => new Response('ok')"}}},
	"deploy_site":                 {"site_id": "site-1", "archive_base64": "H4sIAAAAAAAA/wMAAAAAAAAAAAA="},
	"get_ci_snippet":              {"provider": "github-actions", "app_id": "app-1"},
	"get_logs":                    {"source": "database"},
	"revoke_publishable_key":      {"key_id": 1},
	"revoke_s3_key":               {"key_id": "s3k_00000000000000000000000000000000"},
	"set_bucket_access":           {"bucket": "uploads", "access": map[string]any{"user": map[string]any{"read": "own"}}},
	"set_db_allowed_sources":      {"sources": []any{"203.0.113.7/32"}},
	"set_db_function_permission":  {"function": "public.short_code", "role": "anon", "allowed": true},
	"set_function_outbound_hosts": {"add": []any{"api.example.com"}},
	"set_permission":              {"table": "public.notes", "role": "anon", "operation": "select", "permission": map[string]any{"columns": []any{"id"}}},
	"set_site_preview_mode":       {"site_id": "site-1", "mode": "off"},
	"test_auth_flow":              {"flow": "login", "email": "tester@example.test", "password": "correct horse battery"},
	"track_db_function":           {"function": "public.short_code"},
	"update_app":                  {"app_id": "app-1", "replicas": 1},
}
