package safesql

import (
	"maps"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestPolicy(t *testing.T) {
	for _, tt := range []struct{ allow, deny, accepted, refused string }{
		{"pg_terminate_backend", "", "pg_terminate_backend(1)", "pg_cancel_backend(1)"},
		{"", "now", "count(*)", "now()"},
		{"myapp.*", "myapp.purge_cache", "myapp.score(1)", "myapp.purge_cache()"},
		// A call without a schema may reach any schema: a pattern that names one denies the call, but never allows it.
		{"", "myapp.purge_cache", "other.purge_cache()", "purge_cache()"},
		{"pg_catalog.pg_terminate_backend", "", "pg_catalog.pg_terminate_backend(1)", "pg_terminate_backend(1)"},
		{"pg_catalog.pg_terminate_backend", "", "now()", "public.pg_terminate_backend(1)"},
		{"", "purge_*", "score()", "myapp.purge_cache()"},
		{"", "MyApp.Purge_Cache", "score()", `"MYAPP"."PURGE_CACHE"()`},
		{"*", "now", "lo_import('x'), set_config('a', 'b', false)", "now()"},
		{"my*.f my*.lo_get", "", "myapp.f(), myapp.lo_get(1)", "myapp.f(), lo_get(1)"},
	} {
		p := policy(t, tt.allow, tt.deny)
		test.Equal(t, outcome(Check("SELECT "+tt.accepted, p)), "", tt)
		test.Contains(t, tt.refused+": "+outcome(Check("SELECT "+tt.refused, p)), ": function:")
	}
}

func TestNewPolicyErrors(t *testing.T) {
	for want, lists := range map[string][2][]string{
		`deny-function: invalid pattern "[abc": syntax error in pattern`:         {nil, {"[abc"}},
		`allow-function: invalid pattern "a.[b": syntax error in pattern`:        {{"a.[b"}, nil},
		`allow-function: invalid pattern "a.b.c": at most one '.' (schema.name)`: {{"a.b.c"}, nil},
		`allow-function: invalid pattern "": empty name part`:                    {{""}, nil},
		`deny-function: invalid pattern ".f": empty name part`:                   {nil, {".f"}},
		`deny-function: invalid pattern "s.": empty name part`:                   {nil, {"s."}},
	} {
		_, err := NewPolicy(lists[0], lists[1])
		test.Err(t, err, want)
	}
}

func TestWarnings(t *testing.T) {
	const timeout = " (callers can then change statement_timeout)"
	warning := func(pattern string) string {
		return "WARNING: restricted mode: --allow-function=" + pattern + " re-enables functions denied by default"
	}
	for allow, want := range map[string][]string{
		"": nil, "myapp.score my* now": nil, "pg_terminate_backend": {warning("pg_terminate_backend")}, "pg_*": {warning("pg_*")},
		"lo_get": {warning("lo_get")}, "pg_catalog.pg_notify": {warning("pg_catalog.pg_notify")}, "myapp.*": {warning("myapp.*") + timeout},
		"set_config": {warning("set_config") + timeout}, "*": {warning("*") + timeout}, "pg_notify now dblink_exec": {warning("pg_notify"), warning("dblink_exec")},
	} {
		test.Equal(t, policy(t, allow, "").Warnings(), want, allow)
	}
}

// Each pattern of the denylist, by one name or more.
func TestBuiltinDenylist(t *testing.T) {
	p := policy(t, "", "")
	for _, name := range strings.Fields(`
		lo_import loread lowrite set_config pg_advisory_lock pg_try_advisory_xact_lock pg_notify pg_cancel_backend pg_terminate_backend pg_read_file
		pg_read_file_old pg_read_binary_file pg_ls_dir pg_stat_file pg_reload_conf pg_rotate_logfile pg_rotate_logfile_old pg_switch_wal
		pg_log_standby_snapshot pg_create_restore_point pg_backup_start pg_start_backup pg_stop_backup pg_promote pg_wal_replay_pause
		pg_log_backend_memory_contexts pg_import_system_collations pg_create_physical_replication_slot pg_drop_replication_slot
		pg_copy_logical_replication_slot pg_replication_slot_advance pg_logical_slot_peek_changes pg_logical_emit_message
		pg_replication_origin_create pg_sync_replication_slots binary_upgrade_set_next_pg_type_oid pg_nextoid pg_stop_making_pinned_objects
		pg_extension_config_dump pg_stat_reset pg_stat_reset_shared pg_stat_statements_reset brin_summarize_new_values brin_summarize_range
		brin_desummarize_range gin_clean_pending_list pg_restore_relation_stats pg_restore_attribute_stats pg_clear_relation_stats
		pg_clear_attribute_stats query_to_xml query_to_xml_and_xmlschema cursor_to_xml ts_stat ts_rewrite table_to_xml schema_to_xml_and_xmlschema
		database_to_xml crosstab crosstab2 crosstab_hash connectby xpath_table dblink dblink_exec pg_file_write pg_file_rename pg_file_unlink
		pg_file_sync pg_logdir_ls http http_get`) {
		for _, call := range []string{name, "public." + name, "x." + strings.ToUpper(name)} {
			test.Equal(t, outcome(Check("SELECT "+call+"(1)", p)), "function:"+strings.ToLower(call))
		}
	}
}

// reviewedBuiltins reads catalog_volatile.txt: the volatile functions of pg_catalog reviewed and allowed, one "name reason"
// line each.
func reviewedBuiltins(t testing.TB) map[string]bool {
	t.Helper()
	b, err := os.ReadFile("../../testdata/safesql/catalog_volatile.txt")
	test.NoErr(t, err)
	names := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		f := strings.Fields(line)
		if len(f) == 0 || strings.HasPrefix(f[0], "#") {
			continue
		}
		if len(f) == 1 || names[f[0]] {
			t.Errorf("catalog_volatile.txt: %q has no reason, or is there twice", f[0])
		}
		names[f[0]] = true
	}
	return names
}

// deniedName reports whether the name rules deny a call of the function name.
func deniedName(p *Policy, name string) bool {
	return strings.HasPrefix(outcome(Check(`SELECT "`+name+`"()`, p)), "function:")
}

// The denylist decides before the reviewed lists: a name in both would read as an allowance it is not.
func TestReviewedNotDenied(t *testing.T) {
	p, reviewed := policy(t, "", ""), maps.Clone(reviewedVolatile)
	reviewed["pg_catalog"] = slices.Collect(maps.Keys(reviewedBuiltins(t)))
	for owner, names := range reviewed {
		for _, name := range names {
			if deniedName(p, name) {
				t.Errorf("%s.%s is reviewed as safe but the built-in denylist refuses it: remove it from the reviewed ones", owner, name)
			}
		}
	}
}

func TestReviewedSafe(t *testing.T) {
	for function, want := range map[[2]string]bool{
		{"hypopg", "hypopg_reset"}: true, {"hypopg", "HypoPG_Reset"}: true, {"pgcrypto", "gen_salt"}: true,
		{"pgcrypto", "gen_random_uuid"}: true, // the built-in one never reaches the gate, but an old pgcrypto that owns the name stays usable
		{"hypopg", "hypopg_hide_index"}: false, {"orafce", "fopen"}: false, {"pg_background", "pg_background_run"}: false,
		{"", "hypopg_reset"}: false, {"orafce", "hypopg_reset"}: false, // a function of that name that hypopg does not own
	} {
		test.Equal(t, reviewedSafe(function[0], function[1]), want, function)
	}
}
