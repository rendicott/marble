package memsearch

import (
	"strings"
	"unicode"
)

// stopwords are dropped from the query before it reaches FTS5. The default
// unicode61 tokenizer keeps them, so without this a query word such as "the"
// matches almost every document.
//
// Negations are not stopwords. Dropping "not" inverted a real query
// (stopwords_dropped: ["not"]). FTS5 cannot express NOT inside the OR rung,
// so these stay as ordinary terms and the tool says so.
var stopwords = map[string]bool{
	"the": true, "a": true, "an": true, "and": true, "or": true, "of": true,
	"to": true, "in": true, "for": true, "on": true, "with": true, "is": true,
	"are": true, "was": true, "were": true, "be": true, "been": true, "it": true,
	"this": true, "that": true, "at": true, "by": true, "from": true, "as": true,
}

// negations are content terms. They are never dropped.
var negations = map[string]bool{
	"not": true, "no": true, "never": true, "without": true, "except": true,
	"unless": true, "cannot": true, "nor": true, "none": true,
}

// Query is a user query turned into FTS5 MATCH expressions.
// Terms empty means nothing is searchable: the caller must report no matches
// and must not fall back to a token-OR scan.
type Query struct {
	Raw       string
	Terms     []string // content terms, lowercased, deduplicated, in query order
	Dropped   []string // stopwords and single characters removed, deduplicated
	Negations []string // negation terms kept, in query order
	// Phrase is the whole query as one quoted FTS5 phrase. Empty when the
	// query has fewer than two tokens or no content terms.
	Phrase string
	// Expr is the OR rung: "t1" OR "t2" OR … OR "tn"*. Each content term
	// appears once. The last term is a prefix only, so it is not scored twice.
	Expr string
}

// Tokenize lowercases s and splits it on every rune that is not a letter or
// a digit. That is the same boundary the unicode61 tokenizer uses, so a term
// produced here is a term FTS5 indexed.
func Tokenize(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
}

// BuildQuery strips stopwords and builds the MATCH expressions. Every term is
// emitted inside double quotes with any embedded quote doubled, so FTS5
// operators in user text (NEAR, AND, OR, NOT, *, ^, -, :, parentheses) are
// literals, never syntax. The expressions are bound as SQL parameters.
func BuildQuery(raw string) Query {
	q := Query{Raw: raw}
	toks := Tokenize(raw)
	seenTerm := map[string]bool{}
	seenDrop := map[string]bool{}
	for _, t := range toks {
		if negations[t] {
			if !seenTerm[t] {
				seenTerm[t] = true
				q.Terms = append(q.Terms, t)
				q.Negations = append(q.Negations, t)
			}
			continue
		}
		if stopwords[t] || len([]rune(t)) < 2 {
			if !seenDrop[t] {
				seenDrop[t] = true
				q.Dropped = append(q.Dropped, t)
			}
			continue
		}
		if !seenTerm[t] {
			seenTerm[t] = true
			q.Terms = append(q.Terms, t)
		}
	}
	if len(q.Terms) == 0 {
		return q
	}
	q.Expr = joinTerms(q.Terms, "OR")
	// The phrase keeps stopwords: the documents still contain them, and FTS5
	// phrase matching needs the tokens to be adjacent as written.
	if len(toks) >= 2 {
		q.Phrase = quoteFTS(strings.Join(toks, " "))
	}
	return q
}

// AndExpr is the AND rung: every content term, the last as a prefix.
func (q Query) AndExpr() string {
	return joinTerms(q.Terms, "AND")
}

// OrExpr is the OR rung. It is Expr.
func (q Query) OrExpr() string {
	return q.Expr
}

// AllButOneExpr ANDs every content term except drop. Empty when that leaves
// nothing. The last remaining term is a prefix.
func (q Query) AllButOneExpr(drop string) string {
	if drop == "" || len(q.Terms) < 2 {
		return ""
	}
	keep := make([]string, 0, len(q.Terms)-1)
	for _, t := range q.Terms {
		if t == drop {
			continue
		}
		keep = append(keep, t)
	}
	return joinTerms(keep, "AND")
}

// joinTerms quotes each term once and joins with op. The last term is a
// prefix (`"t"*`), which already matches the exact term, so it is not also
// emitted as an exact phrase. That second phrase was doubling the last
// term's weight and making word order change ranking.
func joinTerms(terms []string, op string) string {
	if len(terms) == 0 {
		return ""
	}
	parts := make([]string, len(terms))
	last := len(terms) - 1
	for i, t := range terms {
		parts[i] = quoteFTS(t)
		// A prefix on a short negation matches unrelated words ("not"* hits
		// "nothing"). Negations stay exact terms.
		if i == last && !negations[t] {
			parts[i] += "*"
		}
	}
	return strings.Join(parts, " "+op+" ")
}

func quoteFTS(s string) string {
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}
