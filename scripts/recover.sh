#!/bin/sh
# Restore a feed's files with stock tools only.
#
# Usage: recover.sh INDEX_FOLDER DATASETS_FOLDER OUTPUT_FOLDER
#
# INDEX_FOLDER is the downloaded index torrent's payload (the folder that
# holds root.txt and segments/). DATASETS_FOLDER holds one downloaded folder per dataset,
# named by dataset ID or by torrent name. OUTPUT_FOLDER must be new or empty;
# files are written as OUTPUT_FOLDER/COLLECTION/PATH.

set -eu
LC_ALL=C
export LC_ALL

die() {
    printf 'recover: %s\n' "$*" >&2
    exit 1
}

# macOS 14 has no sha256sum; macOS 15.2 has it in /sbin. Use shasum -a 256
# where sha256sum is missing.
if command -v sha256sum >/dev/null 2>&1; then
    sha256() { sha256sum "$@"; }
elif command -v shasum >/dev/null 2>&1; then
    sha256() { shasum -a 256 "$@"; }
else
    die "neither sha256sum nor shasum was found"
fi

[ "$#" -eq 3 ] || {
    printf 'usage: %s INDEX_FOLDER DATASETS_FOLDER OUTPUT_FOLDER\n' "$0" >&2
    exit 2
}

index=$1
datasets=$2
out=$3
[ -n "$out" ] || die "output folder is empty"
tab=$(printf '\t')
cr=$(printf '\r')
newline='
'
dir_registry=$newline

[ -d "$index" ] || die "index folder not found: $index"
[ -d "$datasets" ] || die "datasets folder not found: $datasets"

case $index in
    /*) ;;
    *) index=./$index ;;
esac
case $datasets in
    /*) ;;
    *) datasets=./$datasets ;;
esac
case $out in
    /*) ;;
    *) out=./$out ;;
esac

for folder in "$index" "$datasets" "$out"; do
    case $folder in
        *[[:cntrl:]]*) die "folder name contains a control character" ;;
    esac
done

index=$(CDPATH=; export CDPATH; cd -P "$index" && pwd) || die "cannot enter index folder"
datasets=$(CDPATH=; export CDPATH; cd -P "$datasets" && pwd) || die "cannot enter datasets folder"
[ -f "$index/root.txt" ] || die "index folder has no root.txt: $index"
if [ -e "$index/segments" ] || [ -h "$index/segments" ]; then
    [ -d "$index/segments" ] && [ ! -h "$index/segments" ] || die "segments is not a directory or is a symbolic link: $index/segments"
    [ -r "$index/segments" ] && [ -x "$index/segments" ] || die "segments directory is not readable: $index/segments"
fi

if [ -e "$out" ] || [ -h "$out" ]; then
    [ -d "$out" ] || die "output is not a folder: $out"
    [ ! -h "$out" ] || die "output is a symbolic link: $out"
    for entry in "$out"/* "$out"/.[!.]* "$out"/..?*; do
        if [ -e "$entry" ] || [ -h "$entry" ]; then
            die "output folder is not empty: $out"
        fi
    done
else
    mkdir -p "$out" || die "cannot create output folder: $out"
fi
out=$(CDPATH=; export CDPATH; cd -P "$out" && pwd) || die "cannot enter output folder"

# valid_path applies the manifest path rules this script can represent:
# relative, no empty, dot or dot-dot element, no backslash and no carriage
# return. Other control bytes are carried to the output with escapes.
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

stored_rel() {
    h=$1
    printf '%s/%s' "${h%"${h#??}"}" "$h"
}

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
    grep -I '' "$1" > /dev/null
}

dir_known() {
    wanted=$1
    case $dir_registry in
        *"$newline$wanted$newline"*) return 0 ;;
    esac
    return 1
}

make_dirs() {
    current=$1
    rest=$2
    while [ -n "$rest" ]; do
        case $rest in
            */*)
                component=${rest%%/*}
                rest=${rest#*/}
                ;;
            *)
                component=$rest
                rest=
                ;;
        esac
        [ -n "$component" ] || die "empty output directory name"
        parent=$current
        current=$current/$component
        if [ -e "$current" ] || [ -h "$current" ]; then
            [ -d "$current" ] && [ ! -h "$current" ] || die "output path is not a directory: $current"
            dir_known "$current" || die "directory name collision: $component"
        else
            mkdir "$current" || exit 1
            dir_registry="$dir_registry$current$newline"
        fi
    done
}

# Print each entry's magic line and body line, in segment order. The entry
# hash covers exactly those two lines.
entry_pairs() {
    for segment in "$index"/segments/*; do
        [ -f "$segment" ] || continue
        is_segment_file "$segment" || continue
        check_no_nul "$segment" || die "NUL byte in $segment"
        awk '
            /^previous=/ { print previous; print; previous = ""; next }
            { previous = $0 }
        ' "$segment" || exit 1
    done
    printf 'PAIR_END\n'
}

entry_bodies() {
    for segment in "$index"/segments/*; do
        [ -f "$segment" ] || continue
        is_segment_file "$segment" || continue
        check_no_nul "$segment" || die "NUL byte in $segment"
        awk '
            /^previous=/ { print previous "\t" $0; previous = ""; next }
            { previous = $0 }
        ' "$segment" || exit 1
    done
    printf 'END\n'
}

entry_records() {
    entry_pairs | {
        pairs_done=0
        while IFS= read -r magic; do
            if [ "$magic" = "PAIR_END" ]; then
                pairs_done=1
                break
            fi
            IFS= read -r body || exit 1
            case $body in
                previous=*) ;;
                *) exit 1 ;;
            esac
            hex=$(printf '%s\n%s\n' "$magic" "$body" | sha256 | sed 's/^\([0-9a-f]\{64\}\).*$/\1/') || exit 1
            [ "${#hex}" -eq 64 ] || exit 1
            printf '%s\t%s\t%s\n' "$hex" "$magic" "$body"
        done
        [ "$pairs_done" -eq 1 ] || exit 1
        printf 'END\n'
    }
}

# Entries are hashed only when the log has a void to resolve. A large feed
# therefore does not start one hash process per entry.
has_voids=0
for segment in "$index"/segments/*; do
    [ -f "$segment" ] || continue
    is_segment_file "$segment" || continue
    if grep -q ' kind=void ' "$segment"; then
        has_voids=1
        break
    else
        status=$?
        [ "$status" -eq 1 ] || exit 1
    fi
done

entry_input() {
    if [ "$has_voids" -eq 1 ]; then
        entry_records
    else
        entry_bodies
    fi
}

# The first pass folds the log. It is deliberately a recovery fold, not a
# signature or hash-chain check: it applies add, retire, delete and void in
# index order and prints the datasets whose add is still active, in
# add-position order. Voids use the current-state rules, including restoring
# the state before a current retire or delete and skipping cancelled entries.
plan=$(entry_input | awk -F "$tab" -v hash_entries="$has_voids" '
    function base32(hex,    bits, i, v, n, out, chunk, val, j, table) {
        table = "abcdefghijklmnopqrstuvwxyz234567"
        bits = ""
        for (i = 1; i <= length(hex); i++) {
            v = index("0123456789abcdef", substr(hex, i, 1)) - 1
            if (v < 0) return ""
            bits = bits ((v >= 8) ? "1" : "0") \
                       ((v % 8 >= 4) ? "1" : "0") \
                       ((v % 4 >= 2) ? "1" : "0") \
                       ((v % 2 >= 1) ? "1" : "0")
        }
        n = length(bits)
        out = ""
        for (i = 1; i <= n; i += 5) {
            chunk = substr(bits, i, 5)
            while (length(chunk) < 5) chunk = chunk "0"
            val = 0
            for (j = 1; j <= 5; j++) {
                val = val * 2 + (substr(chunk, j, 1) == "1" ? 1 : 0)
            }
            out = out substr(table, val + 1, 1)
        }
        return out
    }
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
        if ($0 == "END") { ended = 1; next }
        if (hash_entries) {
            hex = substr($0, 1, 64)
            rest = substr($0, 66)
            if (length(hex) != 64 || hex !~ /^[0-9a-f]+$/) next
            split_at = index(rest, "\t")
            if (split_at == 0) next
            magic = substr(rest, 1, split_at - 1)
            body = substr(rest, split_at + 1)
        } else {
            split_at = index($0, "\t")
            if (split_at == 0) next
            magic = substr($0, 1, split_at - 1)
            body = substr($0, split_at + 1)
        }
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
        if (keys[2] != "kind") next
        kind = values[2]
        if (kind != "add" && kind != "retire" && kind != "delete" && kind != "void") next
        expected_count = 0
        if (kind == "add") {
            expected[++expected_count] = "previous"
            expected[++expected_count] = "kind"
            expected[++expected_count] = "dataset"
            expected[++expected_count] = "name"
            expected[++expected_count] = "size"
            expected[++expected_count] = "collection"
            expected[++expected_count] = "weight"
        } else if (kind == "retire" || kind == "delete") {
            expected[++expected_count] = "previous"
            expected[++expected_count] = "kind"
            expected[++expected_count] = "dataset"
        } else {
            expected[++expected_count] = "previous"
            expected[++expected_count] = "kind"
            expected[++expected_count] = "entry"
        }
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
        if (kind == "void") {
            target = values[3]
            if (target !~ /^[a-z2-7]+$/ || length(target) != 52) next
            dataset = ""
            name = ""
            collection = ""
            size = ""
            weight = ""
        } else {
            dataset = values[3]
            if (dataset !~ /^[0-9a-f]+$/ || length(dataset) != 40) next
            if (kind == "add") {
                name = values[4]
                size = values[5]
                collection = values[6]
                weight = values[7]
                if (!safe_collection(collection)) next
                if (!valid_name(collection, name)) next
                if (size !~ /^[1-9][0-9]*$/ || size + 0 > 10000000000) next
                if (weight !~ /^[1-9][0-9]*$/ || weight + 0 > 1000000) next
            } else {
                name = ""
                collection = ""
                size = ""
                weight = ""
            }
        }
        if (hash_entries) {
            hash = base32(hex)
            if (hash == "") next
        } else {
            hash = ""
        }
        n++
        entryKind[n] = kind
        entryDataset[n] = dataset
        if (hash_entries) entryIndex[hash] = n
        if (kind == "void") {
            if (target in entryIndex) {
                t = entryIndex[target]
                if (entryKind[t] != "void") {
                    d = entryDataset[t]
                    evCount[d]++
                    k = evCount[d]
                    if (hash_entries) evHash[d, k] = hash
                    evKind[d, k] = "void"
                    evTarget[d, k] = target
                }
            }
        } else {
            d = dataset
            if (kind == "add") {
                addSeen[d] = 1
                if (deletedSeen[d]) unsafe[d] = 1
            } else if (kind == "delete" && addSeen[d]) {
                deletedSeen[d] = 1
            }
            evCount[d]++
            k = evCount[d]
            if (hash_entries) evHash[d, k] = hash
            evKind[d, k] = kind
            if (kind == "add") {
                evPos[d, k] = n
                evName[d, k] = name
                evSize[d, k] = size
                evCollection[d, k] = collection
            }
        }
    }
    END {
        if (!ended) {
            print "recover: short read of the index" | "cat >&2"
            exit 1
        }
        for (ds in evCount) {
            state = "unknown"; sp = 0; current = ""; currentKind = ""
            everAdded = 0
            lastName = ""; lastSize = ""; lastCollection = ""
            count = evCount[ds]
            for (k = 1; k <= count; k++) {
                kind = evKind[ds, k]
                h = evHash[ds, k]
                if (kind == "void") {
                    target = evTarget[ds, k]
                    if (cancelled[target]) continue
                    cancelled[target] = 1
                    if (target != current) continue
                    if (state == "listed") {
                        # Voiding the add in force makes the dataset voided.
                        sp = 0
                        sp = 1
                        stackHash[ds, sp] = h
                        stackKind[ds, sp] = "voidstate"
                        stackState[ds, sp] = "voided"
                        state = "voided"
                        current = h
                        currentKind = "voidstate"
                    } else if (state == "retired" || state == "deleted") {
                        if (sp > 0 && stackHash[ds, sp] == target) sp--
                        revealedVoid = 0
                        while (sp > 0 && cancelled[stackHash[ds, sp]]) {
                            if (stackKind[ds, sp] == "add") {
                                revealedVoid = 1
                                sp = 0
                                break
                            }
                            sp--
                        }
                        if (revealedVoid) {
                            sp = 1
                            stackHash[ds, sp] = h
                            stackKind[ds, sp] = "voidstate"
                            stackState[ds, sp] = "voided"
                            state = "voided"
                            current = h
                            currentKind = "voidstate"
                        } else if (sp > 0) {
                            state = stackState[ds, sp]
                            current = stackHash[ds, sp]
                            currentKind = stackKind[ds, sp]
                        } else {
                            state = "unknown"
                            current = ""
                            currentKind = ""
                        }
                    }
                    continue
                }
                if (kind == "add") {
                    if (state == "listed") continue
                    if (everAdded && (evName[ds, k] != lastName ||
                                      evSize[ds, k] != lastSize ||
                                      evCollection[ds, k] != lastCollection)) continue
                    state = "listed"
                    everAdded = 1
                    current = h
                    currentKind = "add"
                    lastName = evName[ds, k]
                    lastSize = evSize[ds, k]
                    lastCollection = evCollection[ds, k]
                    sp++
                    stackHash[ds, sp] = h
                    stackKind[ds, sp] = "add"
                    stackState[ds, sp] = "listed"
                    stackPos[ds, sp] = evPos[ds, k]
                } else if (kind == "retire") {
                    if (!everAdded) continue
                    if (state == "listed" || state == "retired") {
                        state = "retired"
                        current = h
                        currentKind = "retire"
                        sp++
                        stackHash[ds, sp] = h
                        stackKind[ds, sp] = "retire"
                        stackState[ds, sp] = "retired"
                    }
                } else if (kind == "delete") {
                    if (!everAdded) continue
                    state = "deleted"
                    current = h
                    currentKind = "delete"
                    sp++
                    stackHash[ds, sp] = h
                    stackKind[ds, sp] = "delete"
                    stackState[ds, sp] = "deleted"
                }
            }
            finalState[ds] = state
            finalName[ds] = lastName
            finalCollection[ds] = lastCollection
            if (state == "listed") finalPos[ds] = stackPos[ds, sp]
        }
        refuse = 0
        for (ds in evCount) {
            if (unsafe[ds] && finalState[ds] == "listed" && finalCollection[ds] != "catalog") {
                printf "recover: dataset %s has an add after a delete; an emergency erase cannot be ruled out with stock tools; use a signature-verifying client\n", ds | "cat >&2"
                refuse = 1
            }
        }
        if (refuse) exit 1
        for (i = 1; i <= n; i++) {
            ds = entryDataset[i]
            if (entryKind[i] == "add" && finalState[ds] == "listed" &&
                finalPos[ds] == i && finalCollection[ds] != "catalog") {
                printf "%s\t%s\t%s\t%d\n", ds, finalName[ds], finalCollection[ds], finalPos[ds]
            }
        }
        print "END"
    }
') || die "cannot read the index"
plan_done=0
dataset_rows=
while IFS="$tab" read -r id name collection pos; do
    if [ "$id" = "END" ]; then
        plan_done=1
        continue
    fi
    [ -n "$id" ] || continue
    valid_component "$collection" || die "unsafe collection in index: $collection"
    valid_component "$name" || die "unsafe torrent name in index: $name"
    case $id in
        ''|*[!0-9a-f]*) die "bad dataset ID in index: $id" ;;
    esac
    [ "${#id}" -eq 40 ] || die "bad dataset ID in index: $id"
    case $pos in
        ''|*[!0-9]*) die "bad index position for $id" ;;
    esac

    dir=$datasets/$id
    if [ ! -d "$dir" ]; then
        dir=$datasets/$name
        [ -d "$dir" ] || die "dataset $id ($name) is not in $datasets"
    fi
    [ -f "$dir/manifest" ] || die "dataset $id ($name) has no manifest"
    check_no_nul "$dir/manifest" || die "NUL byte in $dir/manifest"
    has_wholes=0
    if [ -f "$dir/wholes" ]; then
        check_no_nul "$dir/wholes" || die "NUL byte in $dir/wholes"
        has_wholes=1
    fi
    dataset_rows="$dataset_rows$dir	$pos	$collection	$name	$has_wholes
"
done <<RECOVER_PLAN
$plan
RECOVER_PLAN
[ "$plan_done" -eq 1 ] || die "index read did not finish"

# The second pass reads each manifest and wholes file, resolves "later wins"
# between ordinary files and split-file versions, and prints the actions.
actions=$(printf '%s' "$dataset_rows" | awk -F "$tab" -v OFS="$tab" '
    BEGIN {
        for (i = 1; i <= 31; i++) ord[sprintf("%c", i)] = i
        ord[sprintf("%c", 127)] = 127
        cr = sprintf("%c", 13)
    }
    function fail(message) {
        if (!failed) print "recover: " message | "cat >&2"
        failed = 1
        exit 1
    }
    function valid_path(p,    count, elements, i) {
        if (p == "") return 0
        if (substr(p, 1, 1) == "/") return 0
        if (index(p, "\\") != 0) return 0
        if (index(p, cr) != 0) return 0
        if (p ~ /\/$/) return 0
        if (p ~ /^[A-Za-z]:/) return 0
        count = split(p, elements, "/")
        for (i = 1; i <= count; i++) {
            if (elements[i] == "" || elements[i] == "." || elements[i] == "..") return 0
        }
        return 1
    }
    function encode_path(p,    out, i, ch) {
        out = ""
        for (i = 1; i <= length(p); i++) {
            ch = substr(p, i, 1)
            if (ch in ord) out = out sprintf("\\0%03o", ord[ch])
            else out = out ch
        }
        return out
    }
    function parse_line(line, what,    hash, marker, path) {
        if (substr(line, 1, 1) == "\\") {
            fail(what ": escaped paths are not supported: " line)
        }
        if (length(line) < 66) fail(what ": short line")
        hash = substr(line, 1, 64)
        marker = substr(line, 65, 2)
        path = substr(line, 67)
        if (hash !~ /^[0-9a-f][0-9a-f]*$/ || length(hash) != 64) {
            fail(what ": bad hash")
        }
        if (marker != "  " && marker != " *") fail(what ": bad mode marker")
        if (!valid_path(path)) fail(what ": unsafe path: " path)
        parsedHash = hash
        parsedPath = path
    }
    {
        dir = $1; pos = $2 + 0; collection = $3; name = $4; hasWholes = $5
        if (dir == "") next
        wholeCount = 0
        pathCount = 0
        if (hasWholes == "1") {
            file = dir "/wholes"
            rc = 1
            while ((rc = (getline line < file)) > 0) {
                parse_line(line, "wholes")
                if (parsedPath in whole && whole[parsedPath] != parsedHash) {
                    fail("conflicting wholes lines for " parsedPath)
                }
                if (!(parsedPath in whole)) {
                    whole[parsedPath] = parsedHash
                    wholeKeys[++wholeCount] = parsedPath
                }
            }
            close(file)
            if (rc < 0) fail("cannot read " file)
        }
        file = dir "/manifest"
        rc = 1
        while ((rc = (getline line < file)) > 0) {
            parse_line(line, "manifest")
            path = parsedPath
            if (path in seenPath) fail("duplicate manifest path: " path)
            seenPath[path] = 1
            pathKeys[++pathCount] = path
            if (match(path, /\.part[0-9][0-9][0-9][0-9]of[0-9][0-9][0-9][0-9]$/)) {
                suffix = substr(path, RSTART, RLENGTH)
                number = substr(suffix, 6, 4) + 0
                total = substr(suffix, 12, 4) + 0
                if (number < 1 || total < 1 || number > total) {
                    fail("invalid part path: " path)
                }
                original = substr(path, 1, RSTART - 1)
                if (original == "") fail("invalid part path: " path)
                if (!(original in whole)) {
                    fail("part has no wholes line: " path)
                }
                wholeHash = whole[original]
                group = length(collection) ":" collection length(original) ":" original
                group = group length(wholeHash) ":" wholeHash length(total) ":" total
                groupCollection[group] = collection
                groupOriginal[group] = original
                groupWhole[group] = wholeHash
                groupTotal[group] = total
                if (pos > groupPos[group]) groupPos[group] = pos
                if ((group, number) in partDir) {
                    if (partHash[group, number] != parsedHash) conflict[group] = 1
                } else {
                    partDir[group, number] = dir
                    partHash[group, number] = parsedHash
                }
            } else {
                key = length(collection) ":" collection length(path) ":" path
                ordinaryCollection[key] = collection
                ordinaryPath[key] = path
                if (!(key in ordinaryPos) || pos > ordinaryPos[key]) {
                    ordinaryPos[key] = pos
                    ordinaryDir[key] = dir
                    ordinaryHash[key] = parsedHash
                }
            }
        }
        close(file)
        if (rc < 0) fail("cannot read " file)
        for (i = 1; i <= wholeCount; i++) delete whole[wholeKeys[i]]
        for (i = 1; i <= pathCount; i++) delete seenPath[pathKeys[i]]
    }
    END {
        if (failed) exit 1
        for (key in ordinaryPos) {
            winnerPos[key] = ordinaryPos[key]
            winnerKind[key] = "ordinary"
            winnerCollection[key] = ordinaryCollection[key]
            winnerPath[key] = ordinaryPath[key]
        }
        for (group in groupPos) {
            key = length(groupCollection[group]) ":" groupCollection[group]
            key = key length(groupOriginal[group]) ":" groupOriginal[group]
            if (!(key in winnerPos) || groupPos[group] > winnerPos[key]) {
                winnerPos[key] = groupPos[group]
                winnerKind[key] = "split"
                winnerGroup[key] = group
                winnerCollection[key] = groupCollection[group]
                winnerPath[key] = groupOriginal[group]
            }
        }
        for (key in winnerPos) {
            if (winnerKind[key] != "split") continue
            group = winnerGroup[key]
            if (conflict[group]) {
                fail("conflicting part copies for " winnerCollection[key] "/" winnerPath[key])
            }
            total = groupTotal[group]
            for (i = 1; i <= total; i++) {
                if (!((group, i) in partDir)) {
                    fail("missing part " i " of " total " for " winnerCollection[key] "/" winnerPath[key])
                }
            }
        }
        for (key in winnerPos) {
            if (winnerKind[key] == "ordinary") {
                print "O", winnerCollection[key], encode_path(winnerPath[key]), ordinaryDir[key], ordinaryHash[key]
            } else {
                group = winnerGroup[key]
                total = groupTotal[group]
                for (i = 1; i <= total; i++) {
                    print "P", winnerCollection[key], encode_path(winnerPath[key]), groupWhole[group], total, i, partDir[group, i], partHash[group, i]
                }
            }
        }
        print "Z"
    }
') || die "cannot build the recovery plan"
actions_done=0
checks=
part_count=0
while IFS="$tab" read -r kind a b c d e f g; do
    case $kind in
        O)
            collection=$a
            path=$(printf '%b' "$b") || exit 1
            dir=$c
            hash=$d
            valid_component "$collection" || die "unsafe collection: $collection"
            valid_path "$path" || die "unsafe manifest path: $path"
            case $hash in
                ''|*[!0-9a-f]*) die "bad hash for $collection/$path" ;;
            esac
            [ "${#hash}" -eq 64 ] || die "bad hash for $collection/$path"
            parent=${path%/*}
            [ "$parent" = "$path" ] && parent=
            make_dirs "$out" "$collection${parent:+/$parent}"
            destination=$out/$collection/$path
            if [ -e "$destination" ] || [ -h "$destination" ]; then
                die "output path collision: $collection/$path"
            fi
            cp "$dir/$(stored_rel "$hash")" "$destination" || exit 1
            checks="$checks$hash  $collection/$path
"
            ;;
        P)
            collection=$a
            original=$(printf '%b' "$b") || exit 1
            whole=$c
            total=$d
            number=$e
            dir=$f
            hash=$g
            valid_component "$collection" || die "unsafe collection: $collection"
            valid_path "$original" || die "unsafe wholes path: $original"
            case $whole in
                ''|*[!0-9a-f]*) die "bad wholes hash for $collection/$original" ;;
            esac
            [ "${#whole}" -eq 64 ] || die "bad wholes hash for $collection/$original"
            case $hash in
                ''|*[!0-9a-f]*) die "bad part hash for $collection/$original" ;;
            esac
            [ "${#hash}" -eq 64 ] || die "bad part hash for $collection/$original"
            case $total in
                ''|*[!0-9]*) die "bad part count for $collection/$original" ;;
            esac
            case $number in
                ''|*[!0-9]*) die "bad part number for $collection/$original" ;;
            esac
            if [ "$number" -eq 1 ]; then
                parent=${original%/*}
                [ "$parent" = "$original" ] && parent=
                make_dirs "$out" "$collection${parent:+/$parent}"
                destination=$out/$collection/$original
                if [ -e "$destination" ] || [ -h "$destination" ]; then
                    die "output path collision: $collection/$original"
                fi
                : > "$destination" || exit 1
                part_count=0
            fi
            [ "$number" -eq $((part_count + 1)) ] || die "parts out of order for $collection/$original"
            cat "$dir/$(stored_rel "$hash")" >> "$destination" || exit 1
            part_count=$((part_count + 1))
            if [ "$number" -eq "$total" ]; then
                [ "$part_count" -eq "$total" ] || die "wrong part count for $collection/$original"
                checks="$checks$whole  $collection/$original
"
            fi
            ;;
        Z)
            actions_done=1
            ;;
        *)
            if [ -n "$kind" ]; then
                die "bad recovery action: $kind"
            fi
            ;;
    esac
done <<RECOVER_ACTIONS
$actions
RECOVER_ACTIONS

[ "$actions_done" -eq 1 ] || die "recovery plan did not finish"

if [ -n "$checks" ]; then
    printf '%s' "$checks" | (cd "$out" && sha256 -c -) || exit 1
fi

printf 'recovered files are in %s\n' "$out"