validate_api_key() {
  [ -f "$1" ] && [ -s "$1" ] || return 1
  LC_ALL=C awk '
    { lines++; if ($0 !~ /^[!-~]+$/) invalid = 1 }
    END { if (lines != 1 || invalid) exit 1 }
  ' "$1"
}
