#!/usr/bin/env bash

# Copyright The DRA VoIP Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

set -o errexit -o nounset -o pipefail

usage() {
  cat <<'EOF'
Usage: hack/sync-labels.sh [--apply] [--repo OWNER/NAME] [--file PATH]

Makes the labels of a GitHub repository match hack/labels.yaml: creates the
missing ones, updates color, description or letter case where they differ,
and deletes labels that the file does not list.

By default this is a dry run. It reads the current labels with
"gh label list" and prints what it would change; it changes nothing.

  --apply    Make the changes with gh. Labels are public: run this only after
             the repository owner has approved the dry-run output.
  --repo     Repository to sync (default thc1006/dra-voip).
  --file     Label definitions (default hack/labels.yaml).
EOF
}

die() {
  echo "${0##*/}: $*" >&2
  exit 1
}

apply=false
repo=thc1006/dra-voip
file=$(dirname "${BASH_SOURCE[0]}")/labels.yaml
while (($#)); do
  case $1 in
    --apply) apply=true ;;
    --repo) repo=${2:?--repo needs a value}; shift ;;
    --file) file=${2:?--file needs a value}; shift ;;
    -h | --help) usage; exit 0 ;;
    *) usage >&2; exit 2 ;;
  esac
  shift
done

names=() colors=() descs=()
count=0

# scalar LINENO VALUE: prints VALUE without its single quotes, or as is if plain.
scalar() {
  local v=$2
  if [[ $v == \'* ]]; then
    [[ ${#v} -ge 2 && $v == *\' ]] || die "$file line $1: unterminated quote"
    v=${v:1:${#v}-2}
    v=${v//\'\'/\'}
  elif [[ $v == [\"\&\*\!\|\>%@\`\[\{]* || $v == *' #'* || $v == *': '* ]]; then
    die "$file line $1: quote this value in single quotes"
  fi
  printf '%s' "$v"
}

parse() {
  local line n=0 i=-1 key val
  while IFS= read -r line || [[ -n $line ]]; do
    n=$((n + 1))
    [[ $line =~ ^[[:space:]]*(#.*)?$ || $line == labels: ]] && continue
    if [[ $line =~ ^\ \ -\ ([a-z]+):\ (.*)$ ]]; then
      i=$((i + 1))
    elif [[ ! $line =~ ^\ \ \ \ ([a-z]+):\ (.*)$ ]] || ((i < 0)); then
      die "$file line $n: cannot parse"
    fi
    key=${BASH_REMATCH[1]}
    val=$(scalar "$n" "${BASH_REMATCH[2]}") || exit 1
    case $key in
      name) names[i]=$val ;;
      color) colors[i]=$val ;;
      description) descs[i]=$val ;;
      *) die "$file line $n: unknown key $key" ;;
    esac
  done <"$file"
  ((i >= 0)) || die "$file: no labels"
  count=$((i + 1))
}

validate() {
  local i lower
  local -A seen=()
  for ((i = 0; i < count; i++)); do
    [[ -n ${names[i]:-} ]] || die "$file: label $((i + 1)) has no name"
    [[ ${names[i]} != -* ]] || die "$file: ${names[i]}: a name must not start with -"
    [[ ${colors[i]:-} =~ ^[0-9a-f]{6}$ ]] ||
      die "$file: ${names[i]}: color must be six lowercase hex digits"
    [[ -n ${descs[i]:-} ]] || die "$file: ${names[i]}: no description"
    ((${#descs[i]} <= 100)) ||
      die "$file: ${names[i]}: description is over 100 characters"
    # GitHub label names are case-insensitive.
    lower=${names[i],,}
    [[ -z ${seen[$lower]:-} ]] || die "$file: duplicate label ${names[i]}"
    seen[$lower]=1
  done
}

parse
validate

# Current labels, keyed by lower-case name. Names and descriptions are single
# lines on GitHub, so the list comes as three lines per label. The "." keeps
# the newline of an empty last description, which $(...) would drop.
declare -A cur_name=() cur_color=() cur_desc=()
cur_order=()
current=$(gh label list --repo "$repo" --limit 1000 \
  --json name,color,description --jq '.[] | .name, .color, .description' && echo .)
current=${current%.}
while IFS= read -r name && IFS= read -r color && IFS= read -r desc; do
  key=${name,,}
  cur_order+=("$key")
  cur_name[$key]=$name
  cur_color[$key]=${color,,}
  cur_desc[$key]=$desc
done <<<"$current"

run() {
  if $apply; then
    gh "$@"
  fi
}

creates=0 updates=0 deletes=0
declare -A wanted=()
for ((i = 0; i < count; i++)); do
  name=${names[i]} color=${colors[i]} desc=${descs[i]}
  key=${name,,}
  wanted[$key]=1
  if [[ -z ${cur_name[$key]+set} ]]; then
    printf 'create %s\n    color: %s\n    description: %s\n' "$name" "$color" "$desc"
    run label create --repo "$repo" --color "$color" --description="$desc" -- "$name"
    creates=$((creates + 1))
    continue
  fi
  old=${cur_name[$key]}
  [[ $old == "$name" && ${cur_color[$key]} == "$color" && ${cur_desc[$key]} == "$desc" ]] && continue
  echo "update $name"
  [[ $old == "$name" ]] || echo "    name: $old to $name"
  [[ ${cur_color[$key]} == "$color" ]] || echo "    color: ${cur_color[$key]} to $color"
  [[ ${cur_desc[$key]} == "$desc" ]] || printf '    description: "%s" to "%s"\n' "${cur_desc[$key]}" "$desc"
  run label edit --repo "$repo" --name="$name" --color "$color" --description="$desc" -- "$old"
  updates=$((updates + 1))
done

# Deletes come last, so a run that fails while creating or updating labels
# deletes none.
for key in "${cur_order[@]}"; do
  [[ -n ${wanted[$key]:-} ]] && continue
  echo "delete ${cur_name[$key]}"
  run label delete --repo "$repo" --yes -- "${cur_name[$key]}"
  deletes=$((deletes + 1))
done

summary="$creates to create, $updates to update, $deletes to delete"
if $apply; then
  echo "applied to $repo: $summary"
else
  echo "dry run, nothing changed on $repo: $summary"
  echo "after the owner approves this output, rerun with --apply"
fi
