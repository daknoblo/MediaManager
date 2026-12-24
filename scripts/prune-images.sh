#!/usr/bin/env bash
# Removes superseded development and commit images from ghcr.io.
#
# Every push publishes sha-… (main) or sha-dev-… (develop) next to :latest or
# :dev. Only versions that carry nothing but such tags are candidates, and the
# newest KEEP of each branch stay for rollbacks: many pushes to develop must not
# take away the way back on main. The platform images behind a deleted version
# have no tag of their own; they are removed once no remaining tag refers to them.
set -euo pipefail

owner=${OWNER:?}
package=${PACKAGE:?}
keep=${KEEP:-20}
dry_run=${DRY_RUN:-true}
case "$keep" in
  '' | *[!0-9]*) echo "::error::KEEP must be a number, got '$keep'"; exit 1 ;;
esac
[ "$keep" -ge 5 ] || { echo "::error::refusing to keep fewer than 5 rollback images"; exit 1; }

api="/users/$owner/packages/container/$package/versions"
work=$(mktemp -d)
trap 'rm -r -- "$work"' EXIT

remove() { # id description
  if [ "$dry_run" = false ]; then
    echo "deleting $2"
    gh api -X DELETE "$api/$1" --silent
  else
    echo "would delete $2"
  fi
}

# id, digest, creation time, comma-separated tags; newest first
gh api --paginate "$api?per_page=100" \
  --jq '.[] | [.id, .name, .created_at, (.metadata.container.tags | join(","))] | @tsv' > "$work/all"
awk -F'\t' '$4 != ""' "$work/all" > "$work/tagged"
awk -F'\t' '{ n = split($4, tags, ","); for (i = 1; i <= n; i++) if (tags[i] !~ /^sha-/) next; print }' \
  "$work/tagged" | sort -t"$(printf '\t')" -k3,3r > "$work/commits"
awk -F'\t' -v keep="$keep" '++seen[$4 ~ /sha-dev-/] > keep' "$work/commits" > "$work/doomed"
echo "$(wc -l < "$work/commits" | tr -d ' ') commit images, keeping the newest $keep of each branch"

while IFS=$'\t' read -r id _ _ tags; do
  remove "$id" "$tags"
done < "$work/doomed"

# A failed lookup aborts here: without the full list nothing untagged is safe to delete.
cut -f1 "$work/doomed" > "$work/doomed-ids"
: > "$work/referenced"
while IFS=$'\t' read -r id digest _ _; do
  grep -qx "$id" "$work/doomed-ids" && continue
  docker buildx imagetools inspect "ghcr.io/$owner/$package@$digest" --raw > "$work/manifest"
  jq -r '.manifests[]?.digest' "$work/manifest" >> "$work/referenced"
done < "$work/tagged"

# Pushes upload platform images before the tag, so recent ones are left alone.
cutoff=$(date -u -d '2 days ago' +%Y-%m-%dT%H:%M:%SZ 2>/dev/null || date -u -v-2d +%Y-%m-%dT%H:%M:%SZ)
while IFS=$'\t' read -r id digest created tags; do
  [ -z "$tags" ] && [[ "$created" < "$cutoff" ]] || continue
  grep -qx "$digest" "$work/referenced" || remove "$id" "untagged $digest"
done < "$work/all"
