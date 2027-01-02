# Recovery without Trumpet

This is the tested procedure behind design goal 6 and rule 8: once the index
torrent's info hash is known, a stock BitTorrent client and a POSIX shell are
enough to restore every file. It needs no Trumpet binary, no account and no
server. The mechanical form is [`scripts/recover.sh`](../scripts/recover.sh);
CI runs that script on a feed made by `publish` and compares the restored tree
with the published one.

The commands below are the manual form of the same procedure. They use only
`sh`, `grep`, `sed`, `awk`, `cat`, `mkdir`, `cp` and `sha256sum` (or
`shasum -a 256` on macOS versions that have no `sha256sum`). One
difference is cost: the manual loop copies every ordinary version and lets
later copies overwrite it, while `scripts/recover.sh` resolves the winners
first and writes each path once. Prefer the script for a feed with many
replaced versions.

## What this does not check

**This procedure does not verify signatures.** It trusts the index bytes that
match the info hash you were given. It does not verify the root statement,
key history, entry signatures or the policy hash, and it does not reproduce
the emergency-erase signature test. A delete is therefore honoured as a
takedown, without distinguishing an ordinary delete from an emergency erase.
It also assumes the segment files are complete and in index order; it does
not check the entry hash chain. Because an emergency erase depends on
signatures, the script refuses any dataset where a delete that had a prior
add is followed by a later add, even when the delete was ordinary and the
re-add was valid. It cannot prove the delete was not an emergency erase. A
signature-verifying fold is needed for such a feed, which is what
`trumpet rebuild` does.

A person who needs the index verified against the feed address needs a
signature-verifying tool: `trumpet rebuild`, which also accepts folders
downloaded this way with `--from`, or an ed25519 tool that implements the
formats below. The exact signed bytes and key rules are in
[ARCHITECTURE.md](../ARCHITECTURE.md), under "Keys, statements and feed
addresses" and "Index entries, the hash chain, segments and the index
torrent". The root Statement ID is the base32 SHA-256 of `root.txt`; each
entry hash is the base32 SHA-256 of its `trumpet-entry 1` magic line and body
line.

The script also refuses manifest paths that are absolute, contain a `..`
element, contain a backslash, or contain a carriage return. It carries other
control bytes, such as a tab, to the output with escapes. It refuses escaped
`sha256sum` lines (a leading `\`, used for backslashes and newlines). Names
with those escapes need `trumpet rebuild`, or a real
`sha256sum`-format parser.
Empty directories, permissions, timestamps and hard-link relationships are
not restored, as ARCHITECTURE.md says.

## 1. Get the index torrent's info hash

Ask any follower for the feed's current **index version** info hash: 40
lower-case hexadecimal characters. In the follower's data directory, the
pointer is `feeds/<feed address>/index/current`; its second line is the
info hash (the first line is `trumpet-index-pointer 1`). The follower can
also read the info hash from the feed's DHT record.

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
set -eu
cr=$(printf '\r')
if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$@"; }
elif command -v shasum >/dev/null 2>&1; then
    sha256() { shasum -a 256 "$@"; }
else
    echo "sha256sum or shasum is required" >&2
    exit 1
fi
[ -n "$OUT" ] || { echo "output folder is empty" >&2; exit 1; }
case $INDEX in
    /*) ;;
    *) INDEX=./$INDEX ;;
esac
case $DATASETS in
    /*) ;;
    *) DATASETS=./$DATASETS ;;
esac
case $OUT in
    /*) ;;
    *) OUT=./$OUT ;;
esac
for folder in "$INDEX" "$DATASETS" "$OUT"; do
    case $folder in
        *[[:cntrl:]]*) echo "folder name contains a control character" >&2; exit 1 ;;
    esac
done
[ -f "$INDEX/root.txt" ] || { echo "not an index payload: $INDEX" >&2; exit 1; }
if [ -e "$INDEX/segments" ] || [ -h "$INDEX/segments" ]; then
    [ -d "$INDEX/segments" ] && [ ! -h "$INDEX/segments" ] || {
        echo "segments is not a real directory" >&2; exit 1; }
    [ -r "$INDEX/segments" ] && [ -x "$INDEX/segments" ] || {
        echo "segments directory is not readable" >&2; exit 1; }
fi
WORK=${TMPDIR:-/tmp}/trumpet-recover.$$
case $WORK in
    *[[:cntrl:]]*) echo "scratch path contains a control character" >&2; exit 1 ;;
esac
(umask 077 && mkdir "$WORK") || { echo "scratch directory exists: $WORK" >&2; exit 1; }
is_segment_file() {
    name=${1##*/}
    case $name in
        [0-9][0-9][0-9][0-9][0-9][0-9]) ;;
        *) return 1 ;;
    esac
    [ "$name" != "000000" ]
}
check_no_nul() {
    [ -s "$1" ] || return 0
    grep -I '' "$1" > /dev/null || { echo "NUL byte in $1" >&2; exit 1; }
}
if [ -e "$OUT" ] || [ -h "$OUT" ]; then
    [ -d "$OUT" ] || { echo "output is not a folder: $OUT" >&2; exit 1; }
    [ ! -h "$OUT" ] || { echo "output is a symbolic link: $OUT" >&2; exit 1; }
    for entry in "$OUT"/* "$OUT"/.[!.]* "$OUT"/..?*; do
        if [ -e "$entry" ] || [ -h "$entry" ]; then
            echo "output folder is not empty: $OUT" >&2
            exit 1
        fi
    done
else
    mkdir -p "$OUT" || exit 1
fi
```

`INDEX` is the folder that contains `root.txt` (and `policy.txt`) and
`segments/`. `DATASETS` will hold the dataset folders; the script accepts
either dataset-ID names or the torrent names a stock client creates. Run the
remaining commands in this same shell. The manual commands also need an
output filesystem that preserves both case and Unicode normalization. On a
case-insensitive or normalization-insensitive filesystem, two names can merge
and the shell checks can still pass. This includes default macOS APFS, even
in its case-sensitive mode, which still normalizes Unicode. `scripts/recover.sh`
refuses those collisions; use it on such a filesystem.

Write every entry body line to one ordered stream. Read only valid segment
names (`000001` through `999999`); the index format ignores every other name,
including a `.bak` file. Segment names are zero-padded, so shell glob order is
index order:

```
: > "$WORK/entries.pairs"
for s in "$INDEX"/segments/*; do
    [ -f "$s" ] || continue
    is_segment_file "$s" || continue
    check_no_nul "$s" || exit 1
    awk -v pairs="$WORK/entries.pairs" '
        /^previous=/ {
            print previous "\t" $0 >> pairs
            print
            previous = ""
            next
        }
        { previous = $0 }
    ' "$s" || exit 1
done > "$WORK/entries.list"
```

List the adds, and one line per dataset with its dataset ID, torrent name and
collection, from that same ordered stream:

```
grep ' kind=add ' "$WORK/entries.list" || [ "$?" -eq 1 ] || exit 1
grep ' kind=add ' "$WORK/entries.list" |
    sed -n 's/^previous=[^ ]* kind=add dataset=\([0-9a-f]\{40\}\) name=\([^ ]*\) size=[^ ]* collection=\([^ ]*\) weight=[^ ]*.*$/\1 \2 \3/p'
```

The other entry kinds are found in the same stream, so their order relative
to the adds is preserved. The greps above show the body lines; the
`active.list` command below also checks the `trumpet-entry 1` envelope, the
field order and repeated fields. For an index that may carry invalid entries,
use `scripts/recover.sh`, which rejects them in the same way:

```
grep ' kind=retire ' "$WORK/entries.list" || [ "$?" -eq 1 ] || exit 1
grep ' kind=delete ' "$WORK/entries.list" || [ "$?" -eq 1 ] || exit 1
grep ' kind=void ' "$WORK/entries.list" || [ "$?" -eq 1 ] || exit 1
```

Honour them by folding `$WORK/entries.list` in order, one dataset at a time:

- `add` makes the dataset listed, unless it is already listed. After a retire
  or void it lists the dataset again. After a delete that had a prior add,
  stop, even if a retire or void comes later: the stock-tool procedure
  refuses any later add because it cannot tell an ordinary delete from an
  emergency erase. Use a signature-verifying fold, such as
  `trumpet rebuild`.
- `retire` makes a listed dataset retired, or replaces an earlier retire. It
  does nothing while the dataset is deleted or voided. `delete` makes a
  dataset with a prior add deleted; a delete naming a dataset with no prior
  add has no effect.
- A re-add after a retire or void must repeat the last effective add's
  torrent name, size and collection; only the weight may differ. A re-add
  that changes them is ignored.
- `void` names an earlier entry hash, not a dataset ID. Voiding the add in
  force makes the dataset voided. Voiding a retire or delete in force
  restores the state before that entry, skipping cancelled entries. A void
  of an entry that is not in force only cancels it for a later restoration.
  If a restoration would reveal a state supplied by a voided add, the
  dataset is voided, not listed.
- Restore only datasets whose final state is **listed**. Retired, deleted and
  voided datasets are not restored. Skip the reserved `catalog` collection:
  it is metadata, not user data.

For a log with voids, prefer `scripts/recover.sh`: it is the tested
implementation of these rules. It computes each entry hash with `sha256sum`
(or `shasum -a 256`), encodes the digest in base32 with
`awk`, and applies the current-state rules above. It is not a delete-and-
replay of voided entries: a void of an entry that is not in force must leave
the current state alone. By hand, compute the entry hash as base32 of
SHA-256 over the entry's two lines, magic line first, including both LF
bytes.

## 3. Download each dataset

Download **every** dataset ID that the fold leaves listed, except the
reserved `catalog` collection. This recovery is all-or-nothing: a missing
listed dataset stops it, because a later dataset may replace an earlier
path and a split file's parts live in separate datasets. To fetch one
ordinary file from one dataset, use `trumpet retrieve`. A split file needs
all its part datasets and the future feed form of `retrieve`; the current
dataset-ID form writes the part files only.

For each listed dataset ID, add this magnet to the stock client:

```
magnet:?xt=urn:btih:<dataset ID>
```

A stock client normally names the payload folder with the torrent name, for
example `demo-000001`. Put all the downloaded folders under `$DATASETS`. The
script finds either `$DATASETS/<dataset ID>` or `$DATASETS/<torrent name>`.
Catalog datasets are not needed for recovery.

For the common case with no retire, delete or void, every add is active. First
define the two validation helpers the script uses:

```
valid_path() {
    p=$1
    [ -n "$p" ] || return 1
    case $p in
        /*|*\\*|*//*|*/|.|..|./*|../*|*/.|*/..|*/./*|*/../*) return 1 ;;
        *"$cr"*) return 1 ;;
    esac
    case $p in
        [A-Za-z]:*) return 1 ;;
    esac
    return 0
}

valid_component() {
    c=$1
    [ -n "$c" ] || return 1
    [ "$c" != "." ] && [ "$c" != ".." ] || return 1
    case $c in
        */*|*\\*|*=*|*[![:print:]]*|*" "*) return 1 ;;
    esac
    return 0
}

```

Once the datasets are downloaded, write the active dataset folders in index
order to `$WORK/active.list`, one `folder<TAB>collection` per line. This is the
exact command for that common case:

```
awk '
    BEGIN { FS = "\t" }
    function safe_collection(c) {
        if (c == "" || c == "." || c == ".." || length(c) > 248) return 0
        if (c ~ /[=\/\\]/) return 0
        if (c ~ /[^!-~]/) return 0
        return 1
    }
    function valid_name(c, n,    seq) {
        if (length(n) != length(c) + 7) return 0
        if (substr(n, 1, length(c)) != c) return 0
        if (substr(n, length(c) + 1, 1) != "-") return 0
        seq = substr(n, length(c) + 2)
        if (seq == "000000") return 0
        return seq ~ /^[0-9][0-9][0-9][0-9][0-9][0-9]$/
    }
    {
        if (NF != 2) next
        magic = $1
        body = $2
        if (magic != "trumpet-entry 1") next
        if (length(body) > 4095) next
        if (body ~ /[^ -~]/ || body ~ /^ / || body ~ / $/ || body ~ /  /) next
        count = split(body, fields, " ")
        field_count = 0
        bad = 0
        for (i = 1; i <= count; i++) {
            token = fields[i]
            if (token == "") { bad = 1; break }
            eq = index(token, "=")
            if (eq == 0) { bad = 1; break }
            key = substr(token, 1, eq - 1)
            value = substr(token, eq + 1)
            if (key !~ /^[a-z][a-z0-9-]*$/ || value == "" ||
                value ~ /[^!-~]/ || index(value, "=") != 0) {
                bad = 1
                break
            }
            field_count++
            keys[field_count] = key
            values[field_count] = value
        }
        if (bad || field_count == 0) next
        if (keys[2] != "kind" || values[2] != "add") next
        expected[1] = "previous"
        expected[2] = "kind"
        expected[3] = "dataset"
        expected[4] = "name"
        expected[5] = "size"
        expected[6] = "collection"
        expected[7] = "weight"
        expected_count = 7
        position = 1
        for (i = 1; i <= field_count; i++) {
            key = keys[i]
            for (j = 1; j < i; j++) {
                if (keys[j] == key) { bad = 1; break }
            }
            if (bad) break
            known = 0
            for (j = 1; j <= expected_count; j++) {
                if (expected[j] == key) { known = 1; break }
            }
            if (known) {
                if (position > expected_count || key != expected[position]) {
                    bad = 1
                    break
                }
                position++
            } else if (position <= expected_count) {
                bad = 1
                break
            }
        }
        if (bad || position != expected_count + 1) next
        previous = values[1]
        if (previous !~ /^[a-z2-7]+$/ || length(previous) != 52) next
        dataset = values[3]
        if (dataset !~ /^[0-9a-f]+$/ || length(dataset) != 40) next
        name = values[4]
        size = values[5]
        collection = values[6]
        weight = values[7]
        if (!safe_collection(collection)) next
        if (!valid_name(collection, name)) next
        if (size !~ /^[1-9][0-9]*$/ || size + 0 > 10000000000) next
        if (weight !~ /^[1-9][0-9]*$/ || weight + 0 > 1000000) next
        if (seen[dataset]++) next
        print dataset, name, collection
    }
' "$WORK/entries.pairs" > "$WORK/adds.list" || {
    echo "could not read adds" >&2; exit 1; }
while read -r id name collection; do
    [ "$collection" = "catalog" ] && continue
    valid_component "$collection" || { echo "unsafe collection: $collection" >&2; exit 1; }
    valid_component "$name" || { echo "unsafe torrent name: $name" >&2; exit 1; }
    dir=$DATASETS/$id
    [ -d "$dir" ] || dir=$DATASETS/$name
    [ -d "$dir" ] || { echo "missing dataset $id ($name)" >&2; exit 1; }
    printf '%s\t%s\n' "$dir" "$collection"
done < "$WORK/adds.list" > "$WORK/active.list" || {
    echo "could not build active.list" >&2; exit 1; }
```

If a dataset was re-added, list it once, at the position of its latest
effective add. If the log has operator entries, use the fold above rather
than the "every add is active" shortcut.

## 4. Restore names from each manifest

Each dataset's `manifest` is a `sha256sum` file: 64 lower-case hex characters,
two spaces, then the original path relative to the collection root. The
stored bytes are at `<first two hash characters>/<full hash>` inside the
dataset folder.

Define `stored_rel`; the path and collection checks are the `valid_path`
and `valid_component` helpers from step 3:

```
stored_rel() {
    h=$1
    printf '%s/%s' "${h%"${h#??}"}" "$h"
}
```

Then copy the ordinary files, in `$WORK/active.list` order. Later datasets overwrite
earlier ones, which is "later wins" within a collection:

```
tab=$(printf '\t')
checks=
while IFS="$tab" read -r dir collection; do
    [ -n "$dir" ] || continue
    check_no_nul "$dir/manifest" || exit 1
    awk '{ path = substr($0, 67); if (seen[path]++) exit 1 }' "$dir/manifest" || {
        echo "duplicate manifest path in $dir" >&2
        exit 1
    }
    while IFS= read -r line || [ -n "$line" ]; do
        case $line in
            \\*) echo "escaped manifest path; use a real parser" >&2; exit 1 ;;
        esac
        hash=${line%% *}
        rest=${line#"$hash"}
        path=${rest#??}
        [ "${#hash}" -eq 64 ] || { echo "bad manifest line" >&2; exit 1; }
        case $hash in
            *[!0-9a-f]*) { echo "bad manifest hash" >&2; exit 1; } ;;
        esac
        case $rest in
            "  "*|" *"*) ;;
            *) { echo "bad manifest marker" >&2; exit 1; } ;;
        esac
        case $path in
            *.part[0-9][0-9][0-9][0-9]of[0-9][0-9][0-9][0-9])
                original=${path%.part[0-9][0-9][0-9][0-9]of[0-9][0-9][0-9][0-9]}
                awk -v p="$original" '
                    substr($0, 67) == p { found = 1; exit }
                    END { exit found ? 0 : 1 }
                ' "$dir/wholes" || {
                    echo "part has no wholes line: $path" >&2
                    exit 1
                }
                continue
                ;;
        esac
        valid_path "$path" || { echo "unsafe manifest path: $path" >&2; exit 1; }
        parent=${path%/*}
        [ "$parent" = "$path" ] && parent=
        mkdir -p "$OUT/$collection${parent:+/$parent}" || exit 1
        cp "$dir/$(stored_rel "$hash")" "$OUT/$collection/$path" || exit 1
        checks="$checks$hash  $collection/$path
"
    done < "$dir/manifest"
done < "$WORK/active.list"
```

Each ordinary copy adds a check line. Step 6 keeps only the last line for
each path, which is the winner. Part paths are skipped here; the next step
joins them from the dataset folders, so no `.partNNNNofMMMM` file is left in
the output.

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
    valid_component "$collection" || { echo "unsafe collection: $collection" >&2; exit 1; }
    valid_path "$original" || { echo "unsafe wholes path: $original" >&2; exit 1; }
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
    done < "$WORK/active.list"

    [ "$split_position" -gt "$ordinary_position" ] || return 0
    [ -n "$whole" ] || return 0

    total_num=$(printf '%s' "$total" | sed 's/^0*//')
    [ -n "$total_num" ] || total_num=0
    [ "$total_num" -ge 1 ] || { echo "bad part total for $collection/$original" >&2; exit 1; }
    parent=${original%/*}
    [ "$parent" = "$original" ] && parent=
    mkdir -p "$OUT/$collection${parent:+/$parent}" || exit 1
    destination=$OUT/$collection/$original
    : > "$destination" || exit 1

    next=1
    while IFS="$tab" read -r dir c; do
        [ "$c" = "$collection" ] || continue
        [ -f "$dir/wholes" ] || continue
        h=$(awk -v p="$original" '
            substr($0, 67) == p { print substr($0, 1, 64); exit }
        ' "$dir/wholes")
        [ "$h" = "$whole" ] || continue
        line=$(awk -v p="$original.part" '
            index(substr($0, 67), p) == 1 { print; exit }
        ' "$dir/manifest")
        [ -n "$line" ] || continue
        part_hash=${line%% *}
        rest=${line#"$part_hash"}
        part_path=${rest#??}
        suffix=${part_path#"$original.part"}
        number=${suffix%%of*}
        part_total=${suffix#*of}
        [ "$part_total" = "$total" ] || continue
        number_num=$(printf '%s' "$number" | sed 's/^0*//')
        [ -n "$number_num" ] || number_num=0
        if [ "$number_num" -lt 1 ] || [ "$number_num" -gt "$total_num" ]; then
            echo "invalid part number $number for $collection/$original" >&2
            exit 1
        fi
        if [ "$number_num" -ne "$next" ]; then
            echo "parts out of order; use scripts/recover.sh" >&2
            exit 1
        fi
        cat "$dir/$(stored_rel "$part_hash")" >> "$destination" || exit 1
        next=$((next + 1))
    done < "$WORK/active.list"
    [ "$next" -eq $((total_num + 1)) ] || {
        echo "wrong part count for $collection/$original" >&2
        exit 1
    }
    checks="$checks$whole  $collection/$original
"
}

while IFS="$tab" read -r dir collection; do
    [ -n "$dir" ] || continue
    [ -f "$dir/wholes" ] || continue
    check_no_nul "$dir/wholes" || exit 1
    awk '
        {
            hash = substr($0, 1, 64)
            path = substr($0, 67)
            if (path in seen && seen[path] != hash) exit 1
            seen[path] = hash
        }
    ' "$dir/wholes" || { echo "conflicting wholes lines in $dir" >&2; exit 1; }
    awk -v c="$collection" '{print c "\t" substr($0, 67)}' "$dir/wholes"
done < "$WORK/active.list" > "$WORK/split.all"
awk '!seen[$0]++' "$WORK/split.all" > "$WORK/split.list"

while IFS= read -r line; do
    [ -n "$line" ] || continue
    collection=${line%%"$tab"*}
    original=${line#*"$tab"}
    valid_component "$collection" || { echo "unsafe collection: $collection" >&2; exit 1; }
    valid_path "$original" || { echo "unsafe wholes path: $original" >&2; exit 1; }
    restore_split "$collection" "$original"
done < "$WORK/split.list"
```

Run `restore_split` once per distinct original path. The scratch lists stay in `$WORK`; remove that directory after the restore. It writes only when the
split version is later than any ordinary version of that path. The function
expects a split version's part datasets to appear in part-number order, as
`publish` writes them; it stops rather than guess if a re-add breaks that
order. It scans the active list once per split original path and starts an
`awk` for each dataset in the collection. More than a handful of split files
should use `scripts/recover.sh`, which builds its part map in one `awk` pass.

## 6. Check every restored file

The `checks` variable holds one line per ordinary copy and one per joined
split file. Keep only the last line for each output path, which is the
later-wins version, and run one checker from the output folder:

```
if [ -n "$checks" ]; then
    printf '%s' "$checks" |
        awk '{ latest[substr($0, 67)] = $0 }
             END { for (path in latest) print latest[path] }' |
        (cd "$OUT" && sha256 -c -)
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

`scripts/recover.sh` resolves the winner for every path first and writes it
once. The manual loop above is simpler: it copies every ordinary version and
then runs the same winner checks, which costs more local I/O on a feed with
many replaced versions.

`scripts/recover.sh` does exactly this, and its CI test publishes two runs
with tiny caps, a changed file and a split file, downloads the resulting
index and dataset folders, runs the script and compares the output tree with
the source tree. The test also runs the script against folders named by
torrent name, as a stock client would name them.

## The scripted form

The same procedure, including the log fold, "later wins" and split-version
selection, is in `scripts/recover.sh`. It resolves winners before writing,
so it does not copy superseded versions:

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