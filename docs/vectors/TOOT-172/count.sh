#!/bin/sh
# The worked count of decision 0015 (TOOT-172). It needs only sh, sort and awk.
# Numbers are compared as text, so it is exact for any length.
# It starts after the signature check: statements.txt holds one checked body
# line per statement, with the statement's kind in front.
#
#   sh count.sh | diff - expected.txt
set -eu
LC_ALL=C
export LC_ALL
case $0 in */*) cd "${0%/*}" ;; esac

awk -v assembly=a1 -v vote=v1 -v topic=collections -v closes=1800000000 -v options="yes no" '
function value(field) { sub(/^[a-z-]+=/, "", field); return field }
# A number is 1 through 9223372036854775807, with no leading zero.
function number(text) {
	if (text !~ /^[1-9][0-9]*$/) return 0
	return length(text) < 19 || (length(text) == 19 && (text "") <= "9223372036854775807")
}
# Is number 1 greater than number 2? Neither has a leading zero, so the longer
# one is greater, and equal lengths compare as text.
function greater(n1, n2) {
	if (length(n1) != length(n2)) return length(n1) > length(n2)
	return (n1 "") > (n2 "")
}
# Is statement 1 later than statement 2? The greater sequence wins. Equal
# sequences: the body line that sorts last in byte order wins.
function later(seq1, line1, seq2, line2) {
	if (seq1 != seq2) return greater(seq1, seq2)
	return (line1 "") > (line2 "")
}
BEGIN {
	count = split(options, option, " ")
	for (i = 1; i <= count; i++) allowed[option[i]] = 1
	allowed["abstain"] = 1
	allowed["none"] = 1
}
FILENAME == ARGV[1] { if (!($1 in listed)) { listed[$1] = 1; voter[++voters] = $1 }; next }
{ who = value($3); seq = value($4) }
!(who in listed) || !number(seq) { next }
$1 == "ballot" && value($2) == vote && (value($5) in allowed) {
	if (!(who in ballot) || later(seq, $0, ballotseq[who], ballot[who])) {
		ballot[who] = $0; ballotseq[who] = seq; choice[who] = value($5)
	}
}
$1 == "delegation" && value($2) == assembly && value($5) == topic && value($6) != who && number(value($7)) {
	if (!(who in delegation) || later(seq, $0, delegationseq[who], delegation[who])) {
		delegation[who] = $0; delegationseq[who] = seq; delegate[who] = value($6)
		expired[who] = !greater(value($7), closes)
	}
}
END {
	for (i = 1; i <= voters; i++) {
		at = voter[i]; path = at; split("", seen)
		for (;;) {
			if ((at in choice) && choice[at] != "none") { result = choice[at]; carried[at]++; break }
			if (!(at in delegate) || delegate[at] == "none") { result = "not-cast:no-ballot"; break }
			if (expired[at]) { result = "not-cast:expired"; break }
			seen[at] = 1; at = delegate[at]; path = path ">" at
			if (!(at in listed)) { result = "not-cast:not-listed"; break }
			if (at in seen) { result = "not-cast:loop"; break }
		}
		print "path", voter[i], path, result
		sub(/:.*/, "", result); total[result]++
	}
	for (i = 1; i <= count; i++) print "total", option[i], total[option[i]] + 0
	print "total", "abstain", total["abstain"] + 0
	print "total", "not-cast", total["not-cast"] + 0
	for (at in carried) print "carried", at, carried[at]
}' voters.txt statements.txt | sort
