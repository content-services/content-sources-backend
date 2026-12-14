#!/usr/bin/env bash
# Manual test runner for Lightwell permissions (LWLP-6988) against a local `make run`
# with the mock RBAC/Kessel servers. See docs/lightwell-permissions-testing.md for the
# required configs/config.yaml settings.
#
# Usage: scripts/test-lightwell-permissions.sh [flag-on|flag-off|rbac-v1]
#   flag-on  (default) features.kessel.enabled=true,  features.lightwell_rbac.enabled=true  -> phases 1-5, 9
#   flag-off           features.kessel.enabled=true,  features.lightwell_rbac.enabled=false -> phase 6
#   rbac-v1            features.kessel.enabled=false                                        -> phase 7
#
# Env: API (default http://localhost:8000), ORG (default 123), LIMIT (default 200)
# Requires: curl, jq, base64

set -u

MODE="${1:-flag-on}"
API="${API:-http://localhost:8000}"
ORG="${ORG:-123}"
LIMIT="${LIMIT:-200}"
LW="/api/lightwell/v0.1"
CS="/api/content-sources/v1"
NIL_UUID="00000000-0000-0000-0000-000000000000"

PASS=0; FAIL=0; SKIP=0

green() { printf '\033[32m%s\033[0m\n' "$*"; }
red()   { printf '\033[31m%s\033[0m\n' "$*"; }
yellow(){ printf '\033[33m%s\033[0m\n' "$*"; }

# xrhid <user>: a User identity, or a ServiceAccount identity when <user> is "sa:<name>"
xrhid() {
	case "$1" in
	sa:*)
		local n=${1#sa:}
		printf '{"identity":{"org_id":"%s","account_number":"%s","type":"ServiceAccount","service_account":{"username":"%s","user_id":"%s","client_id":"%s"},"internal":{"org_id":"%s"}}}' \
			"$ORG" "$ORG" "$n" "$n" "$n" "$ORG" | base64 -w0 ;;
	*)
		printf '{"identity":{"org_id":"%s","account_number":"%s","type":"User","user":{"username":"%s","user_id":"%s"},"internal":{"org_id":"%s"}}}' \
			"$ORG" "$ORG" "$1" "$1" "$ORG" | base64 -w0 ;;
	esac
}

# status <user> <method> <path> [json-body]
status() {
	local data=()
	if [ $# -ge 4 ]; then data=(-H "Content-Type: application/json" --data "$4"); fi
	curl -s -o /dev/null -w "%{http_code}" -X "$2" -H "x-rh-identity: $(xrhid "$1")" "${data[@]}" "$API$3"
}

# body <user> <path>
body() { curl -s -H "x-rh-identity: $(xrhid "$1")" "$API$2"; }

pass() { PASS=$((PASS + 1)); green "  PASS $1"; }
fail() { FAIL=$((FAIL + 1)); red   "  FAIL $1"; }
skip() { SKIP=$((SKIP + 1)); yellow "  SKIP $1"; }

# expect_code <id> <expected> <user> <method> <path> [body]
expect_code() {
	local id=$1 want=$2; shift 2
	local got; got=$(status "$@")
	if [ "$got" = "$want" ]; then pass "$id $1 $2 $3 -> $got"; else fail "$id $1 $2 $3 -> $got (want $want)"; fi
}

# An unregistered route gets this generic 400 from the RBAC middleware (no matched route).
UNMATCHED_BODY='{"errors":[{"status":400,"detail":"Bad Request"}]}'

# registered <path>: whether the server has a route for <path> (GET as legacy-user)
registered() { [ "$(body legacy-user "$1")" != "$UNMATCHED_BODY" ]; }

# expect_not401 <id> <user> <method> <path> [body]  (passed RBAC; the handler may still reject)
expect_not401() {
	local id=$1; shift
	local got; got=$(status "$@")
	if [ "$got" = "401" ] || [ "$got" = "000" ]; then fail "$id $1 $2 $3 -> $got (want not 401)"; return; fi
	if [ "$got" = "400" ]; then
		local data=()
		if [ $# -ge 4 ]; then data=(-H "Content-Type: application/json" --data "$4"); fi
		local resp; resp=$(curl -s -X "$2" -H "x-rh-identity: $(xrhid "$1")" "${data[@]}" "$API$3")
		if [ "$resp" = "$UNMATCHED_BODY" ]; then fail "$id $1 $2 $3 -> 400 from an unmatched route, not the handler"; return; fi
	fi
	pass "$id $1 $2 $3 -> $got (passed RBAC)"
}

# expect_eq <id> <expected> <actual> <label>
expect_eq() {
	if [ "$2" = "$3" ]; then pass "$1 $4 = '$3'"; else fail "$1 $4 = '$3' (want '$2')"; fi
}

# ---------------------------------------------------------------------------
# Repo discovery (as the legacy user, who sees everything)
# ---------------------------------------------------------------------------
REPOS_JSON=""
discover() {
	REPOS_JSON=$(body legacy-user "$LW/repositories?limit=$LIMIT")
	if ! echo "$REPOS_JSON" | jq -e '.data' >/dev/null 2>&1; then
		red "Could not list repositories as legacy-user. Response: $REPOS_JSON"
		exit 1
	fi
	V_UUID=$(echo "$REPOS_JSON" | jq -r '[.data[] | select((.security_level // "" | ascii_downcase) == "validated")][0].uuid // empty')
	R_UUID=$(echo "$REPOS_JSON" | jq -r '[.data[] | select((.security_level // "" | ascii_downcase) == "remediated")][0].uuid // empty')
	P_UUID=$(echo "$REPOS_JSON" | jq -r '[.data[] | select((.security_level // "" | ascii_downcase) == "predisclosure")][0].uuid // empty')
	echo "Discovered: validated=${V_UUID:-none} remediated=${R_UUID:-none} predisclosure=${P_UUID:-none}"
}

# levels_of_repos <user>: unique security levels from /repositories, or the HTTP code on error
levels_of_repos() {
	local code; code=$(status "$1" GET "$LW/repositories?limit=$LIMIT")
	if [ "$code" != "200" ]; then echo "HTTP $code"; return; fi
	body "$1" "$LW/repositories?limit=$LIMIT" | jq -r '[.data[].security_level // "" | ascii_downcase] | unique | join(",")'
}

# levels_by_field <user> <path> <field> <name|uuid>: map each row's repository reference to a level
levels_by_field() {
	local user=$1 path=$2 field=$3 key=$4
	local rows; rows=$(body "$user" "$path")
	if ! echo "$rows" | jq -e '.data' >/dev/null 2>&1; then echo "error"; return; fi
	jq -rn --argjson repos "$REPOS_JSON" --argjson rows "$rows" --arg field "$field" --arg key "$key" '
		($repos.data | map({key: .[$key], value: (.security_level // "" | ascii_downcase)}) | from_entries) as $lvl
		| [$rows.data[] | .[$field] | ($lvl[.] // "unknown")] | unique | join(",")'
}

expected_levels() { echo "$REPOS_JSON" | jq -r '[.data[].security_level // "" | ascii_downcase] | unique | join(",")'; }

in_list() { case ",$2," in *",$1,"*) return 0 ;; esac; return 1; }

# minus <a-csv> <b-csv>: items of a not in b
minus() { echo "$1" | tr ',' '\n' | while read -r l; do [ -n "$l" ] && ! in_list "$l" "$2" && echo "$l"; done | paste -sd, -; }

# hidden_check <id> <user> <path> <field> <name|uuid> <allowed-levels-csv>
# Checks that <user> sees only rows from <allowed> levels on a list endpoint. legacy-user is the
# control: if it sees no rows outside <allowed>, the check would pass vacuously, so it is skipped.
# If legacy-user sees rows in an allowed level, <user> must see some rows too.
hidden_check() {
	local id=$1 user=$2 path=$3 field=$4 key=$5 allowed=$6
	local control; control=$(levels_by_field legacy-user "$path" "$field" "$key")
	if [ "$control" = "error" ]; then fail "$id control: legacy-user $path returned an error"; return; fi
	local hidden; hidden=$(minus "$(minus "$control" "unknown")" "$allowed")
	if [ -z "$hidden" ]; then skip "$id $user $path: legacy-user sees no rows outside '$allowed' (control '$control')"; return; fi
	local got; got=$(levels_by_field "$user" "$path" "$field" "$key")
	if [ "$got" = "error" ]; then fail "$id $user $path returned an error"; return; fi
	local leaked; leaked=$(minus "$got" "$allowed")
	if [ -n "$leaked" ]; then fail "$id $user $path levels = '$got' (leaked '$leaked', control '$control')"; return; fi
	local shared; shared=$(minus "$(minus "$control" "unknown")" "$hidden")
	if [ -n "$shared" ] && [ -z "$got" ]; then fail "$id $user $path sees nothing, but legacy-user sees '$shared'"; return; fi
	pass "$id $user $path levels = '$got' (hidden '$hidden')"
}

# count_hidden <id> <user> <path>: <user> sees 0 rows on <path>, guarded by legacy-user seeing some
count_hidden() {
	local id=$1 user=$2 path=$3
	local control; control=$(body legacy-user "$path" | jq -r '.data | length' 2>/dev/null)
	if [ -z "$control" ] || [ "$control" = "0" ]; then skip "$id $user $path: legacy-user sees no rows (control '${control:-error}')"; return; fi
	local got; got=$(body "$user" "$path" | jq -r '.data | length' 2>/dev/null)
	expect_eq "$id" 0 "${got:-error}" "$user $path count (control $control)"
}

# ---------------------------------------------------------------------------
phase1() {
	echo; echo "Phase 1: baseline (legacy behavior)"
	local all; all=$(expected_levels)
	if [ -z "$all" ]; then fail "1.1 legacy-user sees no lightwell repos; fix entitlement first"; else pass "1.1 legacy-user levels = '$all'"; fi
	expect_code 1.2 200 legacy-user GET "$CS/repositories/"
	expect_code 1.3 401 no-perms-user GET "$LW/repositories"
}

phase2() {
	echo; echo "Phase 2: repo visibility by role"
	local present; present=$(expected_levels)
	want() { # intersect wanted levels with what exists, in sorted order
		echo "$1" | tr ',' '\n' | while read -r l; do echo ",$present," | grep -q ",$l," && echo "$l"; done | sort | paste -sd, -
	}
	if [ -z "$present" ]; then
		skip "2.1-2.4 legacy-user sees no lightwell repos; visibility checks would be vacuous"
	else
		# A user whose allowed levels cover everything present proves nothing about hiding.
		vis() { # vis <id> <user> <allowed>
			if [ -z "$(minus "$present" "$3")" ]; then skip "$1 $2: no repos outside '$3' exist"; return; fi
			expect_eq "$1" "$(want "$3")" "$(levels_of_repos "$2")" "$2 levels"
		}
		vis 2.1 lw-vr-user remediated,validated
		vis 2.2 lw-vrp-user predisclosure,remediated,validated
		vis 2.3 lw-novel-user predisclosure
		vis 2.4 lw-rebuilds-user validated
		vis 2.4 lw-backports-user remediated
	fi
	expect_code 2.5 401 lw-ch-reader GET "$LW/repositories"
}

phase3() {
	echo; echo "Phase 3: repo-scoped and cross-repo endpoints"
	for prefix in "$LW" "$CS"; do
		if [ -n "${V_UUID:-}" ]; then expect_code 3.1 200 lw-vr-user GET "$prefix/repositories/$V_UUID/packages"; else skip "3.1 no validated repo"; fi
		if [ -n "${P_UUID:-}" ]; then
			expect_code 3.2 404 lw-vr-user GET "$prefix/repositories/$P_UUID/packages"
			expect_code 3.3 200 lw-novel-user GET "$prefix/repositories/$P_UUID/packages"
		else
			skip "3.2/3.3 no predisclosure repo"
		fi
	done

	# 3.4: package detail under a predisclosure python repo; lw-novel-user is the control
	local p_py; p_py=$(echo "$REPOS_JSON" | jq -r '[.data[] | select((.security_level // "" | ascii_downcase) == "predisclosure" and .content_type == "python")][0].uuid // empty')
	local pkg=""
	if [ -n "$p_py" ]; then pkg=$(body legacy-user "$LW/repositories/$p_py/packages?limit=1" | jq -r '.data[0].name // empty'); fi
	if [ -n "$pkg" ]; then
		local control; control=$(status lw-novel-user GET "$LW/repositories/$p_py/python_packages/$pkg")
		if [ "$control" = "404" ] || [ "$control" = "401" ]; then
			skip "3.4 control request as lw-novel-user returned $control"
		else
			expect_code 3.4 404 lw-vr-user GET "$LW/repositories/$p_py/python_packages/$pkg"
		fi
	else
		skip "3.4 no predisclosure python repo with packages"
	fi

	hidden_check 3.5 lw-vr-user "$LW/packages?limit=$LIMIT" repository_uuid uuid validated,remediated
	count_hidden 3.6 lw-vr-user "$LW/packages?security_level=predisclosure&limit=$LIMIT"
	hidden_check 3.7 lw-novel-user "$LW/package_versions?limit=$LIMIT" repository_uuid uuid predisclosure
	hidden_check 3.8 lw-rebuilds-user "$LW/advisories?limit=$LIMIT" repository name validated
	# Advisory rows reference repos by name; names outside the first $LIMIT repos map to "unknown".
	hidden_check 3.9 lw-vr-user "$LW/advisories?limit=$LIMIT" repository name validated,remediated,unknown
	hidden_check 3.9 lw-novel-user "$LW/advisories?limit=$LIMIT" repository name predisclosure,unknown
	hidden_check 3.10 lw-vr-user "$LW/remediations?ecosystem=python&limit=$LIMIT" repository_uuid uuid validated,remediated
	hidden_check 3.10 lw-novel-user "$LW/remediations?ecosystem=python&limit=$LIMIT" repository_uuid uuid predisclosure
	hidden_check 3.10 lw-rebuilds-user "$LW/remediations?ecosystem=python&limit=$LIMIT" repository_uuid uuid validated
	hidden_check 3.11 lw-vr-user "$CS/lightwell/packages?limit=$LIMIT" repository_uuid uuid validated,remediated

	expect_code 3.12 401 lw-vrp-user GET "$CS/repositories/"
}

phase4() {
	echo; echo "Phase 4: Lens, terms, Beacon"
	expect_not401 4.1 lw-vr-user GET "$CS/coverage_reports/$NIL_UUID"
	expect_code 4.2 401 lw-rebuilds-user GET "$CS/coverage_reports/$NIL_UUID"
	expect_code 4.2 401 lw-novel-user GET "$CS/coverage_reports/$NIL_UUID"
	expect_code 4.2 401 lw-backports-user GET "$CS/coverage_reports/$NIL_UUID"

	if ! registered "$LW/terms/required"; then
		skip "4.3 terms routes not registered (terms service not configured)"
	else
		expect_not401 4.3 lw-novel-user GET "$LW/terms/required"
		expect_not401 4.3 lw-ch-reader GET "$LW/terms/required"
		expect_code 4.3 401 no-perms-user GET "$LW/terms/required"
	fi

	expect_not401 4.4 lw-ch-reader GET "$CS/lightwell/beacon/status/"
	expect_code 4.4 401 lw-vr-user GET "$CS/lightwell/beacon/status/"
	expect_not401 4.5 stams-user GET "$CS/lightwell/beacon/status/"
}

phase5() {
	echo; echo "Phase 5: clearinghouse"
	expect_not401 5.1 lw-ch-editor POST "$LW/clearinghouse/submissions/create" '{}'
	expect_code 5.2 401 lw-ch-reader POST "$LW/clearinghouse/submissions/create" '{}'
	expect_not401 5.3 lw-ch-reader GET "$LW/clearinghouse/submissions"
	expect_code 5.4 401 lw-vr-user GET "$LW/clearinghouse/submissions"
	expect_not401 5.5 stams-user GET "$LW/clearinghouse/submissions"
	expect_not401 5.6 stams-user POST "$LW/clearinghouse/submissions/$NIL_UUID/process"
	expect_not401 5.7 no-perms-user POST "$LW/clearinghouse/submissions/$NIL_UUID/process"
	expect_code 5.8 401 stams-user POST "$LW/clearinghouse/submissions/create" '{}'
}

# Every lw-* user is denied on every Lightwell route (flag off or RBAC v1).
lightwell_users_denied() {
	local id=$1
	for user in lw-vr-user lw-vrp-user lw-novel-user lw-rebuilds-user lw-backports-user lw-ch-reader lw-ch-editor; do
		expect_code "$id" 401 "$user" GET "$LW/repositories"
		expect_code "$id" 401 "$user" GET "$LW/packages"
		expect_code "$id" 401 "$user" GET "$LW/clearinghouse/submissions"
	done
}

phase6() {
	echo; echo "Phase 6: feature flag off (expects lightwell_rbac disabled)"
	lightwell_users_denied 6.1
	phase1
	expect_not401 6.3 stams-user GET "$LW/clearinghouse/submissions"
	expect_not401 6.3 stams-user GET "$CS/lightwell/beacon/status/"
}

phase7() {
	echo; echo "Phase 7: RBAC v1 (expects kessel disabled)"
	lightwell_users_denied 7.1
	phase1
	expect_not401 7.3 stams-user GET "$LW/clearinghouse/submissions"
	expect_not401 7.3 stams-user GET "$CS/lightwell/beacon/status/"
	expect_not401 7.3 stams-user POST "$LW/clearinghouse/submissions/$NIL_UUID/process"
}

# Phase 9: deny matrix. Every user against one route per family. A user is expected to pass RBAC
# (not 401) only on families its permissions grant, and to get 401 everywhere else.
#   pkg        any packages.* permission         any        any lightwell permission
#   lens       packages.rebuilds + backports     chread     submission:read, or in the CID mapping
#   chwrite    submission:upload                 legacyread legacy content-sources read only
#   write      content-sources write (nobody here has it)
MATRIX_ROUTES=(
	"pkg|GET|$LW/repositories"
	"pkg|GET|$LW/packages?limit=1"
	"pkg|GET|$LW/advisories?limit=1"
	"pkg|GET|$LW/remediations?ecosystem=python&limit=1"
	"pkg|GET|$LW/repositories/$NIL_UUID/packages"
	"pkg|GET|$CS/lightwell/packages?limit=1"
	"any|GET|$LW/features/"
	"lens|GET|$CS/coverage_reports/$NIL_UUID"
	"chread|GET|$LW/clearinghouse/submissions"
	"chread|GET|$CS/lightwell/beacon/status/"
	"chwrite|POST|$LW/clearinghouse/submissions/create"
	"chwrite|DELETE|$LW/clearinghouse/submissions/$NIL_UUID"
	"legacyread|GET|$CS/templates/"
	"legacyread|GET|$CS/repositories/$NIL_UUID"
	"write|POST|$CS/repositories/"
)
MATRIX_USERS=(
	"legacy-user|pkg any lens chread chwrite legacyread"
	"lw-vr-user|pkg any lens"
	"lw-vrp-user|pkg any lens"
	"lw-novel-user|pkg any"
	"lw-rebuilds-user|pkg any"
	"lw-backports-user|pkg any"
	"lw-ch-reader|any chread"
	"lw-ch-editor|any chread chwrite"
	"stams-user|chread"
	"no-perms-user|"
	"sa:sa-noperms|"
)

phase9() {
	echo; echo "Phase 9: deny matrix"
	local u r user grants family method path
	for u in "${MATRIX_USERS[@]}"; do
		user=${u%%|*}; grants=" ${u#*|} "
		for r in "${MATRIX_ROUTES[@]}"; do
			IFS='|' read -r family method path <<<"$r"
			local body=()
			[ "$method" = "POST" ] && body=('{}')
			if [[ "$grants" == *" $family "* ]]; then
				expect_not401 "9[$family]" "$user" "$method" "$path" "${body[@]}"
			else
				expect_code "9[$family]" 401 "$user" "$method" "$path" "${body[@]}"
			fi
		done
	done

	echo "  -- malformed identities"
	local got
	got=$(curl -s -o /dev/null -w "%{http_code}" "$API$LW/repositories")
	expect_eq 9.1 400 "$got" "no x-rh-identity status"
	got=$(curl -s -o /dev/null -w "%{http_code}" -H "x-rh-identity: not-base64" "$API$LW/repositories")
	expect_eq 9.2 400 "$got" "garbage x-rh-identity status"
	local noid
	noid=$(printf '{"identity":{"org_id":"%s","type":"User","user":{"username":"lw-vr-user"},"internal":{"org_id":"%s"}}}' "$ORG" "$ORG" | base64 -w0)
	got=$(curl -s -o /dev/null -w "%{http_code}" -H "x-rh-identity: $noid" "$API$LW/repositories")
	expect_eq 9.3 401 "$got" "lw-vr-user identity without user_id status"
}

# ---------------------------------------------------------------------------
command -v jq >/dev/null || { red "jq is required"; exit 1; }
echo "Mode: $MODE  API: $API  ORG: $ORG"
discover

case "$MODE" in
	flag-on)  phase1; phase2; phase3; phase4; phase5; phase9 ;;
	flag-off) phase6 ;;
	rbac-v1)  phase7 ;;
	*) red "unknown mode: $MODE (use flag-on, flag-off, or rbac-v1)"; exit 2 ;;
esac

echo
echo "Results: $PASS passed, $FAIL failed, $SKIP skipped"
echo "Phase 8 (Kessel call count) is manual: check debug logs for CheckRead/CheckBulk."
[ "$FAIL" -eq 0 ]
