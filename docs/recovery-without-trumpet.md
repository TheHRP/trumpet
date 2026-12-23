# Recovery without Trumpet

This is the tested procedure behind design goal 6 and rule 8: once the index
torrent's info hash is known, a stock BitTorrent client and a POSIX shell are
enough to restore every file. It needs no Trumpet binary, no account and no
server. The mechanical form is [`scripts/recover.sh`](../scripts/recover.sh);
CI runs that script on a feed made by `publish` and compares the restored tree
with the published one.

The commands below are the same steps the script runs. They use only `sh`,
`grep`, `sed`, `awk`, `cat`, `mkdir`, `cp` and `sha256sum`.

## What this does not check

**This procedure does not verify signatures.** It trusts the index bytes that
match the info hash you were given. It does not verify the root statement,
key history, entry signatures or the policy hash, and it does not reproduce
the emergency-erase signature test. A delete is therefore honoured as a
takedown, without distinguishing an ordinary delete from an emergency erase.
It also assumes the segment files are complete and in index order; it does
not check the entry hash chain.

A person who needs the index verified against the feed address needs Trumpet
(`trumpet rebuild`) or an ed25519 tool. The exact signed bytes and key rules
are in [ARCHITECTURE.md](../ARCHITECTURE.md), under "Keys, statements and
feed addresses" and "Index entries, the hash chain, segments and the index
torrent". The root Statement ID is the base32 SHA-256 of `root.txt`; each
entry hash is the base32 SHA-256 of its `trumpet-entry 1` magic line and body
line.

The script also refuses manifest paths that are absolute, contain a `..`
element, contain a backslash, or contain a control byte. It refuses escaped
`sha256sum` lines (a leading `\`, used for backslashes and newlines). Names
with those escapes need `trumpet rebuild` or a real `sha256sum`-format parser.
Empty directories, permissions, timestamps and hard-link relationships are
not restored, as ARCHITECTURE.md says.

## 1. Get the index torrent's info hash

Ask any follower for the feed's current **index version** info hash: 40
lower-case hexadecimal characters. The follower can read it from the
`index/current` name in its data directory, or from the feed's DHT record.

This is the one step a stock BitTorrent client cannot do. Reading the feed's
DHT record needs Trumpet or a tool that speaks BEP 44, exactly as the known
weakness in ARCHITECTURE.md admits. From the index torrent onward, the stock
client takes over.

If you also want to check the feed's identity later, ask for the feed address
at the same time.

## 2. Download the index and read the dataset IDs

Add this magnet to the stock client, with DHT enabled so it can find peers:

```
magnet:?xt=urn:btih:<index info hash>
```

The downloaded payload is the index folder. Set:

```
INDEX=/path/to/index
DATASETS=/path/to/downloaded-datasets
OUT=/path/to/restored
LC_ALL=C
export LC_ALL
```

`INDEX` is the folder that contains `root.txt` (and `policy.txt`) and
`segments/`. `DATASETS` will hold the dataset folders; the script accepts
either dataset-ID names or the torrent names a stock client creates.

List the add entries in index order. Segment names are zero-padded, so shell
glob order is index order:

```
for s in "$INDEX"/segments/*; do
    [ -f "$s" ] || continue
    grep -h '^previous=[a-z2-7]\{52\} kind=add ' "$s" || :
done
```

For one line per dataset with its dataset ID, torrent name and collection:

```
for s in "$INDEX"/segments/*; do
    [ -f "$s" ] || continue
    grep -h '^previous=[a-z2-7]\{52\} kind=add ' "$s" || :
done | sed -n 's/^previous=[^ ]* kind=add dataset=\([0-9a-f]\{40\}\) name=\([^ ]*\) size=[^ ]* collection=\([^ ]*\) weight=[^ ]*.*$/\1 \2 \3/p'
```

The other entry kinds are found the same way:

```
grep -h ' kind=retire ' "$INDEX"/segments/*
grep -h ' kind=delete ' "$INDEX"/segments/*
grep -h ' kind=void ' "$INDEX"/segments/*
```

Honour them by folding the log in index order, one dataset at a time:

- `add` makes the dataset listed, unless it is already listed. After a retire,
  delete or void it lists the dataset again.
- `retire` makes it retired. `delete` makes it deleted.
- `void` names an earlier entry hash, not a dataset ID. Voiding the add in
  force makes the dataset voided. Voiding a retire or delete in force
  restores the state before that entry. A void of an entry that is not in
  force only cancels it for a later restoration.
- Restore only datasets whose final state is **listed**. Retired, deleted and
  voided datasets are not restored. Skip the reserved `catalog` collection:
  it is metadata, not user data.

For a log with voids, `scripts/recover.sh` is the tested implementation. It
computes each entry hash with `sha256sum`, encodes the digest in base32 with
`awk`, and applies the current-state rules above. It is not a delete-and-
replay of voided entries: a void of an entry that is not in force must leave
the current state alone. By hand, compute the entry hash as base32 of
SHA-256 over the entry's two lines, magic line first, including both LF
bytes.

For the common case with no retire, delete or void, every add is active. Once
the datasets are downloaded, write the active dataset folders in index order
to `active.list`, one `folder<TAB>collection` per line. This is the exact
command for that common case:

```
for s in "$INDEX"/segments/*; do
    [ -f "$s" ] || continue
    grep -h '^previous=[a-z2-7]\{52\} kind=add ' "$s" || :
done | sed -n 's/^previous=[^ ]* kind=add dataset=\([0-9a-f]\{40\}\) name=\([^ ]*\) size=[^ ]* collection=\([^ ]*\) weight=[^ ]*.*$/\1 \2 \3/p' |
while read -r id name collection; do
    [ "$collection" = "catalog" ] && continue
    dir=$DATASETS/$id
    [ -d "$dir" ] || dir=$DATASETS/$name
    [ -d "$dir" ] || { echo "missing dataset $id ($name)" >&2; exit 1; }
    printf '%s\t%s\n' "$dir" "$collection"
done > active.list
```

If a dataset was re-added, list it once, at the position of its latest
effective add. If the log has operator entries, use the fold above rather
than the "every add is active" shortcut.

## 3. Download each dataset

For each wanted dataset ID, add this magnet to the stock client:

```
magnet:?xt=urn:btih:<dataset ID>
```

A stock client normally names the payload folder with the torrent name, for
example `demo-000001`. Put all the downloaded folders under `$DATASETS`. The
script finds either `$DATASETS/<dataset ID>` or `$DATASETS/<torrent name>`.
Catalog datasets are not needed for recovery.

## 4. Restore names from each manifest

Each dataset's `manifest` is a `sha256sum` file: 64 lower-case hex characters,
two spaces, then the original path relative to the collection root. The
stored bytes are at `<first two hash characters>/<full hash>` inside the
dataset folder.

Define the two helpers the script uses:

```
valid_path() {
    p=$1
    [ -n "$p" ] || return 1
    case $p in
        /*|*\\*|*//*|*/|.|..|./*|../*|*/.|*/..|*/./*|*/../*) return 1 ;;
    esac
    case $p in
        [A-Za-z]:*) return 1 ;;
    esac
    if printf '%s' "$p" | grep -q '[[:cntrl:]]'; then
        return 1
    fi
    return 0
}

stored_rel() {
    h=$1
    printf '%s/%s' "${h%"${h#??}"}" "$h"
}
```

Then copy the ordinary files, in `active.list` order. Later datasets overwrite
earlier ones, which is "later wins" within a collection:

```
tab=$(printf '\t')
checks=
while IFS="$tab" read -r dir collection; do
    [ -n "$dir" ] || continue
    while IFS= read -r line || [ -n "$line" ]; do
        case $line in
            \\*) echo "escaped manifest path; use a real parser" >&2; exit 1 ;;
        esac
        hash=$(printf '%s\n' "$line" | sed -n 's/^\([0-9a-f]\{64\}\) [ *]\(.*\)$/\1/p')
        path=$(printf '%s\n' "$line" | sed -n 's/^\([0-9a-f]\{64\}\) [ *]\(.*\)$/\2/p')
        [ "${#hash}" -eq 64 ] || { echo "bad manifest line" >&2; exit 1; }
        case $path in
            *.part[0-9][0-9][0-9][0-9]of[0-9][0-9][0-9][0-9]) continue ;;
        esac
        valid_path "$path" || { echo "unsafe manifest path: $path" >&2; exit 1; }
        parent=${path%/*}
        [ "$parent" = "$path" ] && parent=
        mkdir -p "$OUT/$collection${parent:+/$parent}" || exit 1
        cp "$dir/$(stored_rel "$hash")" "$OUT/$collection/$path" || exit 1
        printf '%s  %s\n' "$hash" "$collection/$path" |
            (cd "$OUT" && sha256sum -c -) || exit 1
    done < "$dir/manifest"
done < active.list
```

Each ordinary file is checked as it is copied. A later copy of the same path
is checked again, so the final bytes of every path have passed `sha256sum -c`.
Part paths are skipped here; the next step joins them from the dataset
folders, so no `.partNNNNofMMMM` file is left in the output.

## 5. Join split files in name order

A split file has one part per dataset. Its `wholes` line is the SHA-256 of the
full file and its original path. The part number and total are in the part
path: `name.part0001of0003`, `name.part0002of0003`, `name.part0003of0003`.

For each distinct path named by a `wholes` file, run the function below. It:

1. finds the last active dataset in index order that names the original path
   in `wholes`, which identifies the winning version by its whole-file hash;
2. checks whether a later ordinary file won instead;
3. `cat`s the parts in part-number order into `OUT/collection/path`;
4. adds the whole-file hash to the final check list.

```sh
restore_split() {
    collection=$1
    original=$2
    tab=$(printf '\t')
    position=0
    ordinary_position=0
    split_position=0
    whole=
    total=

    while IFS="$tab" read -r dir c; do
        [ "$c" = "$collection" ] || continue
        position=$((position + 1))
        if awk -v p="$original" '
            substr($0, 67) == p { found = 1; exit }
            END { exit found ? 0 : 1 }
        ' "$dir/manifest"; then
            ordinary_position=$position
        fi
        [ -f "$dir/wholes" ] || continue
        h=$(awk -v p="$original" '
            substr($0, 67) == p { print substr($0, 1, 64); exit }
        ' "$dir/wholes")
        [ -n "$h" ] || continue
        line=$(awk -v p="$original.part" '
            index(substr($0, 67), p) == 1 { print substr($0, 67); exit }
        ' "$dir/manifest")
        t=$(printf '%s\n' "$line" | sed -n 's/^.*\.part[0-9]\{4\}of\([0-9]\{4\}\)$/\1/p')
        [ -n "$t" ] || continue
        split_position=$position
        whole=$h
        total=$t
    done < active.list

    [ "$split_position" -gt "$ordinary_position" ] || return 0
    [ -n "$whole" ] || return 0

    total_num=$(printf '%s' "$total" | sed 's/^0*//')
    [ -n "$total_num" ] || total_num=0
    parent=${original%/*}
    [ "$parent" = "$original" ] && parent=
    mkdir -p "$OUT/$collection${parent:+/$parent}" || exit 1
    destination=$OUT/$collection/$original
    : > "$destination" || exit 1

    n=1
    while [ "$n" -le "$total_num" ]; do
        number=$(printf '%04d' "$n")
        want=$original.part${number}of${total}
        found=0
        while IFS="$tab" read -r dir c; do
            [ "$c" = "$collection" ] || continue
            [ -f "$dir/wholes" ] || continue
            h=$(awk -v p="$original" '
                substr($0, 67) == p { print substr($0, 1, 64); exit }
            ' "$dir/wholes")
            [ "$h" = "$whole" ] || continue
            line=$(awk -v p="$want" '
                substr($0, 67) == p { print; exit }
            ' "$dir/manifest")
            [ -n "$line" ] || continue
            part_hash=$(printf '%s\n' "$line" | sed -n 's/^\([0-9a-f]\{64\}\) [ *].*$/\1/p')
            cat "$dir/$(stored_rel "$part_hash")" >> "$destination" || exit 1
            found=1
            break
        done < active.list
        [ "$found" -eq 1 ] || { echo "missing part $want" >&2; exit 1; }
        n=$((n + 1))
    done
    checks="$checks$whole  $collection/$original
"
}

while IFS="$tab" read -r dir collection; do
    [ -n "$dir" ] || continue
    [ -f "$dir/wholes" ] || continue
    while IFS= read -r line || [ -n "$line" ]; do
        original=$(printf '%s\n' "$line" | sed -n 's/^[0-9a-f]\{64\} [ *]\(.*\)$/\1/p')
        [ -n "$original" ] || continue
        restore_split "$collection" "$original"
    done < "$dir/wholes"
done < active.list
```

Running `restore_split` more than once for the same original path is
harmless: it selects the same winning version and rewrites the same bytes.
The function writes only when the split version is later than any ordinary
version of that path.

## 6. Check every restored file

Every ordinary file was checked as it was copied. The `checks` variable holds
one `sha256sum` line per joined split file. Check those from the output
folder:

```
if [ -n "$checks" ]; then
    printf '%s' "$checks" | (cd "$OUT" && sha256sum -c -)
fi
```

Every line must end in `OK`. A mismatch means the downloaded dataset did not
match its manifest or `wholes` line, or a later-wins step was done out of
order. Do not use the output until every line passes.

The stock BitTorrent client already checked each piece against the torrent
metadata. This final check ties the restored names and the joined split files
back to the manifest and `wholes` hashes.

## 7. Later wins, and the order to use

The rule is local to one collection: when two active adds name the same
collection and path, the one later in the index wins. The same path in two
collections is two files.

The mechanical order is:

1. read the active datasets in index order (segment order, then entry order);
2. copy ordinary files in that order, so a later `cp` replaces an earlier one;
3. join a split file only when its last part-dataset position is later than
   the last ordinary position for that path, and use only parts with the
   winning `wholes` hash;
4. check every restored file.

`scripts/recover.sh` does exactly this, and its CI test publishes two runs
with tiny caps, a changed file and a split file, downloads the resulting
index and dataset folders, runs the script and compares the output tree with
the source tree. The test also runs the script against folders named by
torrent name, as a stock client would name them.

## The scripted form

The same steps, including the log fold, "later wins" and split-version
selection, are in `scripts/recover.sh`:

```
sh scripts/recover.sh "$INDEX" "$DATASETS" "$OUT"
```

`OUT` must be new or empty. The script writes `OUT/<collection>/<path>`, never
outside `OUT`, and refuses unsafe manifest paths. It exits non-zero on a bad
manifest, a missing dataset or part, a conflicting part copy, or a failed
SHA-256 check.

## Stock-client test status

A separate test behind the `network` build tag uses `aria2c`, when installed,
to download a dataset from a loopback Trumpet seeder and compares the bytes.
The test introduces the two peers with a throwaway loopback tracker; the
transfer itself is ordinary BitTorrent. It is not part of `make check`, which
stays offline. Run it on its own with:

```
go test -tags network -count=1 -run TestStockClientDownloadsFromLoopbackSeeder ./internal/publish
```

`make network-test` runs it with the other network-tagged tests. The pull
request for this procedure records the manual run of that test.