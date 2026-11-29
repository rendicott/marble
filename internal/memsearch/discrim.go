package memsearch

import "math"

// DiscriminationShare is the corpus fraction a content term must fall under
// to count as distinctive. 0.135 is the share at which a term starts to
// separate the incident queries (a term in more of the corpus than this
// carries almost no IDF). The threshold is a share, not an IDF constant:
// IDFThreshold derives the FTS5 IDF that this share implies for a given N.
const DiscriminationShare = 0.135

// TermStat is one content term's document frequency in the index.
// DF is a MATCH count on the quoted term, which is the df FTS5 uses.
// N is the number of indexed documents. Share is DF/N (0 when N is 0).
// IDF is FTS5's own formula, ln((N-n+0.5)/(n+0.5)), clamped to at least 1e-6.
type TermStat struct {
	Term  string
	DF, N int
	Share float64
	IDF   float64
}

// TermStats counts each term with FTS5. No auxiliary table: one MATCH count
// per term, N from mem_doc.
func (ix *Index) TermStats(terms []string) ([]TermStat, error) {
	var n int
	if err := ix.sql.QueryRow(`SELECT COUNT(*) FROM mem_doc`).Scan(&n); err != nil {
		return nil, err
	}
	out := make([]TermStat, 0, len(terms))
	for _, term := range terms {
		var df int
		if err := ix.sql.QueryRow(`SELECT count(*) FROM mem_fts WHERE mem_fts MATCH ?`, quoteFTS(term)).Scan(&df); err != nil {
			return nil, err
		}
		share := 0.0
		if n > 0 {
			share = float64(df) / float64(n)
		}
		out = append(out, TermStat{
			Term:  term,
			DF:    df,
			N:     n,
			Share: share,
			IDF:   ftsIDF(n, df),
		})
	}
	return out, nil
}

// ftsIDF is the IDF FTS5 scores with. Values at or below 0 become 1e-6,
// which is what a term in half the corpus or more contributes.
func ftsIDF(n, df int) float64 {
	return ftsIDFFloat(float64(n), float64(df))
}

func ftsIDFFloat(n, df float64) float64 {
	denom := df + 0.5
	numer := n - df + 0.5
	if denom <= 0 || numer <= 0 {
		return 1e-6
	}
	idf := math.Log(numer / denom)
	if idf < 1e-6 {
		return 1e-6
	}
	return idf
}

// IDFThreshold is the FTS5 IDF of a term whose share is DiscriminationShare
// in a corpus of n documents. It is computed from N so a caller that wants
// an IDF cutoff does not hardcode one.
func IDFThreshold(n int) float64 {
	if n <= 0 {
		return 1e-6
	}
	return ftsIDFFloat(float64(n), DiscriminationShare*float64(n))
}

// Discrimination summarises term stats.
// distinctive is true when at least one content term's share is below
// DiscriminationShare. An empty slice is not distinctive.
func Discrimination(stats []TermStat) (maxIDF, meanIDF, minShare float64, distinctive bool) {
	if len(stats) == 0 {
		return 0, 0, 0, false
	}
	minShare = stats[0].Share
	var sum float64
	for _, st := range stats {
		if st.IDF > maxIDF {
			maxIDF = st.IDF
		}
		sum += st.IDF
		if st.Share < minShare {
			minShare = st.Share
		}
		if st.Share < DiscriminationShare {
			distinctive = true
		}
	}
	meanIDF = sum / float64(len(stats))
	return maxIDF, meanIDF, minShare, distinctive
}

// lowestIDFTerm is the content term all-but-one drops. Ties break toward the
// higher document frequency, then the earlier query term.
func lowestIDFTerm(terms []string, stats []TermStat) string {
	if len(terms) == 0 {
		return ""
	}
	idf := map[string]float64{}
	df := map[string]int{}
	for _, st := range stats {
		idf[st.Term] = st.IDF
		df[st.Term] = st.DF
	}
	drop := terms[0]
	for _, t := range terms[1:] {
		ti, di := idf[t], df[t]
		bi, bd := idf[drop], df[drop]
		if ti < bi || (ti == bi && di > bd) {
			drop = t
		}
	}
	return drop
}
