# usage: OPENSSL=... sh check.sh key.txt signed.txt work-folder
set -eu
key=$1 file=$2 w=$3; o=${OPENSSL:-openssl}; label=COMPSIG-MLDSA65-Ed25519-SHA512
mkdir "$w"
unb32() { tr -d '\n' | tr a-z A-Z | awk '{ while (length($0) % 8) $0 = $0 "="; print }' | base32 -d; }
# the key file must hash to the name used in the signature line
name=$(sed -n 's/^signature \([a-z2-7]*\) .*/\1/p' "$file" | head -n 1)
got=$(head -n 2 "$key" | $o dgst -sha256 -binary | base32 | tr -d '=\n' | tr A-Z a-z)
[ "$got" = "$name" ] || { echo "key name does not match"; exit 1; }
sed -n 's/^public //p' "$key" | unb32 > "$w/pk"
want=$(sed -n 's/.*mldsa65-ed25519-sha256=\([a-z2-7]*\)$/\1/p' "$key")
[ "$($o dgst -sha256 -binary "$w/pk" | base32 | tr -d '=\n' | tr A-Z a-z)" = "$want" ] || { echo "public key does not match"; exit 1; }
{ printf '\060\202\007\262\060\013\006\011\140\206\110\001\145\003\004\003\022\003\202\007\241\000'; head -c 1952 "$w/pk"; } > "$w/ml.der"
{ printf '\060\052\060\005\006\003\053\145\160\003\041\000'; tail -c 32 "$w/pk"; } > "$w/ed.der"
sed -n "s/^signature $name //p" "$file" | head -n 1 | unb32 > "$w/sig"
head -c 3309 "$w/sig" > "$w/ml.sig"; tail -c 64 "$w/sig" > "$w/ed.sig"
{ printf 'CompositeAlgorithmSignatures2025%s\000' $label; head -n 2 "$file" | $o dgst -sha512 -binary; } > "$w/m"
$o pkeyutl -verify -pubin -keyform DER -inkey "$w/ml.der" -rawin -in "$w/m" -sigfile "$w/ml.sig" -pkeyopt context-string:$label
$o pkeyutl -verify -pubin -keyform DER -inkey "$w/ed.der" -rawin -in "$w/m" -sigfile "$w/ed.sig"
