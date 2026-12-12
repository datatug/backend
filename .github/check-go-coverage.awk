# Go reports the same block from multiple test packages with -coverpkg.
# Merge only identical spans. Different columns on the same line are distinct.
NR == 1 { if ($0 !~ /^mode: (atomic|count|set)$/) bad=1; next }
NF != 3 || $1 !~ /[.]go:[1-9][0-9]*[.][1-9][0-9]*,[1-9][0-9]*[.][1-9][0-9]*$/ || $2 !~ /^[0-9]+$/ || $3 !~ /^[0-9]+$/ || ($1 in statements && statements[$1] != $2) {
    print "Invalid Go coverage record:", $0
    bad=1
    next
}
{
    statements[$1]=$2
    hits[$1]+=$3
}
END {
    if (NR < 2) { print "Missing Go coverage"; exit 1 }
    for (span in statements) {
        total+=statements[span]
        if (statements[span] > 0 && hits[span] == 0) {
            print "Uncovered Go source range:", span
            bad=1
        }
    }
    if (bad) { print "Expected a valid profile with zero uncovered Go lines"; exit 1 }
    print total+0, "statements, zero uncovered Go lines"
}
