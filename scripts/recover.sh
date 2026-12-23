#!/bin/sh
# Restore a feed's files with stock tools only.
#
# Usage: recover.sh INDEX_FOLDER DATASETS_FOLDER OUTPUT_FOLDER
#
# INDEX_FOLDER is the downloaded index torrent's payload (the folder that
# holds segments/). DATASETS_FOLDER holds one downloaded folder per dataset,
# named by dataset ID or by torrent name. OUTPUT_FOLDER must be new or empty;
# files are written as OUTPUT_FOLDER/COLLECTION/PATH.

set -eu

die() {
    printf 'recover: %s\n' "$*" >&2
    exit 1
}

[ "$#" -eq 3 ] || {
    printf 'usage: %s INDEX_FOLDER DATASETS_FOLDER OUTPUT_FOLDER\n' "$0" >&2
    exit 2
}

index=$1
datasets=$2
out=$3
tab=$(printf '\t')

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
    if printf '%s' "$folder" | grep -q '[[:cntrl:]]'; then
        die "folder name contains a control character"
    fi
done

index=$(CDPATH=; export CDPATH; cd -P "$index" && pwd) || die "cannot enter index folder"
datasets=$(CDPATH=; export CDPATH; cd -P "$datasets" && pwd) || die "cannot enter datasets folder"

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
# relative, no empty, dot or dot-dot element, no backslash, no control byte.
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

valid_component() {
    c=$1
    [ -n "$c" ] || return 1
    [ "$c" != "." ] && [ "$c" != ".." ] || return 1
    case $c in
        */*|*\\*|*=*) return 1 ;;
    esac
    if printf '%s' "$c" | grep -q '[^!-~]'; then
        return 1
    fi
    if printf '%s' "$c" | grep -q '[[:cntrl:]]'; then
        return 1
    fi
    return 0
}

stored_rel() {
    h=$1
    printf '%s/%s' "${h%"${h#??}"}" "$h"
}

make_parent() {
    base=$1
    path=$2
    parent=${path%/*}
    if [ "$parent" = "$path" ]; then
        mkdir -p "$base" || exit 1
    else
        mkdir -p "$base/$parent" || exit 1
    fi
}

# Print each entry's magic line and body line, in segment order. The entry
# hash covers exactly those two lines.
entry_pairs() {
    for segment in "$index"/segments/*; do
        [ -f "$segment" ] || continue
        awk '
            /^previous=/ { print previous; print; next }
            { previous = $0 }
        ' "$segment" || exit 1
    done
    printf 'PAIR_END\n'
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
            hex=$(printf '%s\n%s\n' "$magic" "$body" | sha256sum | sed 's/^\([0-9a-f]\{64\}\).*$/\1/') || exit 1
            [ "${#hex}" -eq 64 ] || exit 1
            printf '%s\t%s\n' "$hex" "$body"
        done
        [ "$pairs_done" -eq 1 ] || exit 1
        printf 'END\n'
    }
}

# The first pass folds the log. It is deliberately a recovery fold, not a
# signature or hash-chain check: it applies add, retire, delete and void in
# index order and prints the datasets whose add is still active, in
# add-position order.
plan=$(entry_records | awk -F "$tab" '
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
        return seq ~ /^[0-9][0-9][0-9][0-9][0-9][0-9]$/
    }
    {
        if ($0 == "END") { ended = 1; next }
        hex = substr($0, 1, 64)
        body = substr($0, 66)
        if (hex !~ /^[0-9a-f][0-9a-f]*$/ || length(hex) != 64) next
        count = split(body, fields, " ")
        kind = ""; dataset = ""; name = ""; collection = ""; target = ""
        for (i = 1; i <= count; i++) {
            eq = index(fields[i], "=")
            if (eq == 0) continue
            key = substr(fields[i], 1, eq - 1)
            value = substr(fields[i], eq + 1)
            if (key == "kind") kind = value
            else if (key == "dataset") dataset = value
            else if (key == "name") name = value
            else if (key == "collection") collection = value
            else if (key == "entry") target = value
        }
        if (kind != "add" && kind != "retire" && kind != "delete" && kind != "void") next
        if (kind == "void") {
            if (target !~ /^[a-z2-7][a-z2-7]*$/ || length(target) != 52) next
        } else {
            if (dataset !~ /^[0-9a-f][0-9a-f]*$/ || length(dataset) != 40) next
        }
        if (kind == "add") {
            if (!safe_collection(collection)) next
            if (!valid_name(collection, name)) next
        }
        hash = base32(hex)
        if (hash == "") next
        n++
        entryHash[n] = hash
        entryKind[n] = kind
        entryDataset[n] = dataset
        entryName[n] = name
        entryCollection[n] = collection
        entryIndex[hash] = n
        if (kind == "void") {
            if (target in entryIndex) {
                t = entryIndex[target]
                if (entryKind[t] != "void") cancelled[target] = 1
            }
        }
    }
    END {
        if (!ended) {
            print "recover: short read of the index" | "cat >&2"
            exit 1
        }
        for (i = 1; i <= n; i++) {
            if (cancelled[entryHash[i]]) continue
            kind = entryKind[i]
            dataset = entryDataset[i]
            if (kind == "add") {
                if (state[dataset] == "listed") continue
                state[dataset] = "listed"
                seen[dataset] = 1
                currentHash[dataset] = entryHash[i]
                currentName[dataset] = entryName[i]
                currentCollection[dataset] = entryCollection[i]
                currentPos[dataset] = i
            } else if (kind == "retire") {
                if (!seen[dataset]) continue
                if (state[dataset] == "listed") state[dataset] = "retired"
            } else if (kind == "delete") {
                if (!seen[dataset]) continue
                state[dataset] = "deleted"
            }
        }
        for (i = 1; i <= n; i++) {
            dataset = entryDataset[i]
            if (entryKind[i] == "add" && state[dataset] == "listed" &&
                currentHash[dataset] == entryHash[i] &&
                currentCollection[dataset] != "catalog") {
                printf "%s\t%s\t%s\t%d\n", dataset, currentName[dataset], currentCollection[dataset], currentPos[dataset]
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
    printf '%s' "$id" | grep -q '^[0-9a-f]\{40\}$' || die "bad dataset ID in index: $id"
    printf '%s' "$pos" | grep -q '^[0-9][0-9]*$' || die "bad index position for $id"

    dir=$datasets/$id
    if [ ! -d "$dir" ]; then
        dir=$datasets/$name
        [ -d "$dir" ] || die "dataset $id ($name) is not in $datasets"
    fi
    [ -f "$dir/manifest" ] || die "dataset $id ($name) has no manifest"
    has_wholes=0
    if [ -f "$dir/wholes" ]; then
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
    function fail(message) {
        if (!failed) print "recover: " message | "cat >&2"
        failed = 1
        exit 1
    }
    function valid_path(p,    count, elements, i) {
        if (p == "") return 0
        if (substr(p, 1, 1) == "/") return 0
        if (index(p, "\\") != 0) return 0
        if (p ~ /[[:cntrl:]]/) return 0
        if (p ~ /^[A-Za-z]:/) return 0
        count = split(p, elements, "/")
        for (i = 1; i <= count; i++) {
            if (elements[i] == "" || elements[i] == "." || elements[i] == "..") return 0
        }
        return 1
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
                group = collection SUBSEP original SUBSEP wholeHash SUBSEP total
                groupOut[group] = collection SUBSEP original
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
                key = collection SUBSEP path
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
    }
    END {
        if (failed) exit 1
        for (key in ordinaryPos) {
            winnerPos[key] = ordinaryPos[key]
            winnerKind[key] = "ordinary"
        }
        for (group in groupPos) {
            key = groupOut[group]
            if (!(key in winnerPos) || groupPos[group] > winnerPos[key]) {
                winnerPos[key] = groupPos[group]
                winnerKind[key] = "split"
                winnerGroup[key] = group
            }
        }
        for (key in winnerPos) {
            if (winnerKind[key] != "split") continue
            group = winnerGroup[key]
            if (conflict[group]) {
                split(key, parts, SUBSEP)
                fail("conflicting part copies for " parts[1] "/" parts[2])
            }
            total = groupTotal[group]
            for (i = 1; i <= total; i++) {
                if (!((group, i) in partDir)) {
                    split(key, parts, SUBSEP)
                    fail("missing part " i " of " total " for " parts[1] "/" parts[2])
                }
            }
        }
        for (key in winnerPos) {
            split(key, parts, SUBSEP)
            if (winnerKind[key] == "ordinary") {
                print "O", parts[1], parts[2], ordinaryDir[key], ordinaryHash[key]
            } else {
                group = winnerGroup[key]
                total = groupTotal[group]
                for (i = 1; i <= total; i++) {
                    print "P", parts[1], parts[2], groupWhole[group], total, i, partDir[group, i], partHash[group, i]
                }
            }
        }
        print "Z"
    }
') || die "cannot build the recovery plan"

actions_done=0
checks=
set --
while IFS="$tab" read -r kind a b c d e f g; do
    case $kind in
        O)
            collection=$a
            path=$b
            dir=$c
            hash=$d
            valid_component "$collection" || die "unsafe collection: $collection"
            valid_path "$path" || die "unsafe manifest path: $path"
            printf '%s' "$hash" | grep -q '^[0-9a-f]\{64\}$' || die "bad hash for $collection/$path"
            make_parent "$out/$collection" "$path"
            cp "$dir/$(stored_rel "$hash")" "$out/$collection/$path" || exit 1
            checks="$checks$hash  $collection/$path
"
            ;;
        P)
            collection=$a
            original=$b
            whole=$c
            total=$d
            number=$e
            dir=$f
            hash=$g
            valid_component "$collection" || die "unsafe collection: $collection"
            valid_path "$original" || die "unsafe wholes path: $original"
            printf '%s' "$whole" | grep -q '^[0-9a-f]\{64\}$' || die "bad wholes hash for $collection/$original"
            printf '%s' "$hash" | grep -q '^[0-9a-f]\{64\}$' || die "bad part hash for $collection/$original"
            case $total in
                ''|*[!0-9]*) die "bad part count for $collection/$original" ;;
            esac
            case $number in
                ''|*[!0-9]*) die "bad part number for $collection/$original" ;;
            esac
            if [ "$number" -eq 1 ]; then
                set --
                make_parent "$out/$collection" "$original"
                destination=$out/$collection/$original
            fi
            [ "$#" -gt 0 ] || [ "$number" -eq 1 ] || die "parts out of order for $collection/$original"
            set -- "$@" "$dir/$(stored_rel "$hash")"
            if [ "$number" -eq "$total" ]; then
                [ "$#" -eq "$total" ] || die "wrong part count for $collection/$original"
                cat "$@" > "$destination" || exit 1
                checks="$checks$whole  $collection/$original
"
                set --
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
    printf '%s' "$checks" | (cd "$out" && sha256sum -c -) || exit 1
fi

printf 'recovered files are in %s\n' "$out"