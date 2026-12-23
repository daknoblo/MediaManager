#!/usr/bin/env bash
# This repository is public. Viewing histories are personal, so tables must not
# get in, not even as test data: tests build theirs from invented titles.
set -euo pipefail

found=0
report() {
  echo "::error file=$1::$2 Remove it, also from the history of the branch."
  found=1
}
header='^("?title"?[,;	]"?date"?|.*"?profile name"?[,;	].*"?start time"?)'
while IFS= read -r -d '' file; do
  [[ -f $file ]] || continue
  case "$(tr '[:upper:]' '[:lower:]' <<<"${file##*/}")" in
    *.csv | *.tsv | *.xls | *.xlsx | *.ods | *.zip) report "$file" "Tables and archives do not belong here." ;;
    *viewingactivity* | *viewinghistory*) report "$file" "This looks like a viewing history." ;;
    *)
      # Byte order mark, zero bytes of UTF-16 and carriage returns would hide it.
      first=$(head -c 400 -- "$file" | LC_ALL=C tr -d '\000\r\357\273\277\376\377' | LC_ALL=C sed -n 1p)
      if LC_ALL=C grep -Eiq "$header" <<<"$first"; then
        report "$file" "This looks like a viewing history."
      fi
      ;;
  esac
done < <(git ls-files -z --cached --others --exclude-standard)
((found == 0)) && echo "No viewing histories in the repository."
exit "$found"
