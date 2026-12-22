#!/bin/sh
set -eu

cd "${1:-.}"

grep -rl 'ParseConfig' internal | while read -r file; do
  sed -i 's/ParseConfig/DecodeConfig/g' "$file"
done
