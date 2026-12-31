# usage: [OPENSSL=<path>] sh check-signature.sh <public key file> <signed statement> <new work folder>
# Checks the signature by the key in the first file. Needs OpenSSL 3.5 or later and base32.
set -eu
key=$1 file=$2 w=$3; o=${OPENSSL:-openssl}; label=COMPSIG-MLDSA65-Ed25519-SHA512
fail() { echo "$1" >&2; exit 1; }
b32() { base32 | tr -d '=\n' | tr A-Z a-z; }
unb32() { tr -d '\n' | tr a-z A-Z | awk '{ while (length($0) % 8) $0 = $0 "="; print }' | base32 -d; }
mkdir "$w"
# The key name is the hash of the first two lines, and the second line pins the public key.
name=$(head -n 2 "$key" | $o dgst -sha256 -binary | b32)
echo "key name: $name"
sed -n 's/^public //p' "$key" | unb32 > "$w/pk"
want=$(sed -n '2s/.*mldsa65-ed25519-sha256=\([a-z2-7]*\)$/\1/p' "$key")
[ "$(wc -c < "$w/pk")" -eq 1984 ] && [ "$($o dgst -sha256 -binary "$w/pk" | b32)" = "$want" ] || fail "public key does not match its hash"
loc=$(sed -n '2s/^locator=\([a-z2-7]\{52\}\) .*/\1/p' "$key")
[ "${#loc}" -eq 52 ] && [ "$(printf %s "$loc" | unb32 | b32)" = "$loc" ] || fail "malformed locator"
[ "$loc" != "$(tail -c 32 "$w/pk" | b32)" ] || fail "the locator is the Ed25519 half of the key"
# Write the file again from its values: any other byte in it is an error.
printf 'trumpet-public-key 1\nlocator=%s mldsa65-ed25519-sha256=%s\npublic %s\n' "$loc" "$want" "$(b32 < "$w/pk")" | cmp -s - "$key" || fail "malformed public key file"
{ printf '\060\202\007\262\060\013\006\011\140\206\110\001\145\003\004\003\022\003\202\007\241\000'; head -c 1952 "$w/pk"; } > "$w/ml.der"
{ printf '\060\052\060\005\006\003\053\145\160\003\041\000'; tail -c 32 "$w/pk"; } > "$w/ed.der"
{ printf 'CompositeAlgorithmSignatures2025%s\000' $label; head -n 2 "$file" | $o dgst -sha512 -binary; } > "$w/m"
$o pkey -pubin -inform DER -in "$w/ml.der" -noout 2> "$w/log" || fail "cannot check: this openssl does not support ML-DSA-65"
# A signer may have several lines. One line with two good halves is enough.
sed -n "s/^signature $name //p" "$file" > "$w/lines"
[ -s "$w/lines" ] || fail "no signature line by this key"
while IFS= read -r line; do
    printf %s "$line" | unb32 > "$w/sig" || continue
    [ "$(wc -c < "$w/sig")" -eq 3373 ] && [ "$(b32 < "$w/sig")" = "$line" ] || continue
    head -c 3309 "$w/sig" > "$w/ml.sig"; tail -c 64 "$w/sig" > "$w/ed.sig"
    if $o pkeyutl -verify -pubin -keyform DER -inkey "$w/ml.der" -rawin -in "$w/m" -sigfile "$w/ml.sig" -pkeyopt context-string:$label > "$w/log" 2>&1 &&
        $o pkeyutl -verify -pubin -keyform DER -inkey "$w/ed.der" -rawin -in "$w/m" -sigfile "$w/ed.sig" >> "$w/log" 2>&1; then
        echo "valid: both halves"
        exit 0
    fi
done < "$w/lines"
fail "INVALID: no signature line by this key has two good halves"
