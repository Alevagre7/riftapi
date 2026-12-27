package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

const (
	// cardSelectCols projects cards.updated_at into $.metadata.updated_on and
	// cards.first_seen_at into $.metadata.first_seen_on at read time without
	// mutating the stored payload bytes.
	cardSelectCols = `riftbound_id, public_code, set_id, collector_number, name, clean_name, ` +
		`CASE WHEN updated_at IS NOT NULL OR first_seen_at IS NOT NULL ` +
		`THEN json_set(payload, '$.metadata.updated_on', updated_at, '$.metadata.first_seen_on', first_seen_at) ` +
		`ELSE payload END`
	cardSelectColsAliased = `c.riftbound_id, c.public_code, c.set_id, c.collector_number, c.name, c.clean_name, ` +
		`CASE WHEN c.updated_at IS NOT NULL OR c.first_seen_at IS NOT NULL ` +
		`THEN json_set(c.payload, '$.metadata.updated_on', c.updated_at, '$.metadata.first_seen_on', c.first_seen_at) ` +
		`ELSE c.payload END`
)

// CardRow is the database-level representation of a Card. The full
// card JSON lives in Payload as raw bytes; the other fields are the
// denormalised columns that the API indexes on.
type CardRow struct {
	RiftboundID     string
	PublicCode      string // empty when the upstream doesn't provide one
	SetID           string
	CollectorNumber int
	Name            string
	CleanName       string // lowercased, punctuation-stripped; searched by /cards/name
	Payload         []byte
}

// CardStringField identifies an allowlisted JSON string field on Card.
type CardStringField int

const (
	CardFieldType CardStringField = iota + 1
	CardFieldSupertype
	CardFieldRarity
	CardFieldArtist
)

// CardIntField identifies an allowlisted JSON integer field on Card.
type CardIntField int

const (
	CardFieldEnergy CardIntField = iota + 1
	CardFieldMight
	CardFieldPower
)

// CardArrayField identifies an allowlisted JSON string-array field on Card.
type CardArrayField int

const (
	CardFieldDomains CardArrayField = iota + 1
	CardFieldTags
)

func cardArgs(row CardRow) []any {
	var publicCode sql.NullString
	if row.PublicCode != "" {
		publicCode = sql.NullString{String: row.PublicCode, Valid: true}
	}
	return []any{
		row.RiftboundID, publicCode, row.SetID, row.CollectorNumber,
		row.Name, row.CleanName, row.Payload,
	}
}

// escapeLikePattern wraps query as a SQL LIKE substring pattern and escapes
// wildcard and escape characters (\, %, _) for use with ESCAPE '\'.
func escapeLikePattern(query string) string {
	replacer := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + replacer.Replace(query) + "%"
}

// GetCardByRiftboundID returns the card with the given riftbound_id (e.g.
// "ogn-011") or sql.ErrNoRows if no such card exists. The match is
// case-insensitive.
func (s *Store) GetCardByRiftboundID(ctx context.Context, id string) (*CardRow, error) {
	const q = `SELECT ` + cardSelectCols + ` FROM cards WHERE riftbound_id = ? COLLATE NOCASE`
	return scanCardRow(s.db.QueryRowContext(ctx, q, id))
}

// ListCardVariants returns every card sharing the same set_id and
// collector_number as riftboundID, ordered by riftbound_id. Returns
// sql.ErrNoRows when riftboundID does not exist in the store.
func (s *Store) ListCardVariants(ctx context.Context, riftboundID string) (*CardRow, []*CardRow, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, nil, fmt.Errorf("begin read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	base, err := scanCardRow(tx.QueryRowContext(ctx,
		`SELECT `+cardSelectCols+` FROM cards WHERE riftbound_id = ? COLLATE NOCASE`,
		riftboundID))
	if err != nil {
		return nil, nil, err
	}

	variants, err := scanCardRows(ctx, tx, `
		SELECT `+cardSelectCols+`
		FROM cards
		WHERE set_id = ? COLLATE NOCASE AND collector_number = ?
		ORDER BY riftbound_id ASC
	`, base.SetID, base.CollectorNumber)
	if err != nil {
		return nil, nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, nil, fmt.Errorf("commit read tx: %w", err)
	}
	return base, variants, nil
}

// SearchCardsByExactName returns every card whose name matches exactly,
// case-insensitively. Alternate art and other variants can share a name,
// so an exact name lookup must not discard all but the first row.
func (s *Store) SearchCardsByExactName(ctx context.Context, name string) ([]*CardRow, error) {
	const q = `
		SELECT ` + cardSelectCols + `
		FROM cards WHERE name = ? COLLATE NOCASE
		ORDER BY name, set_id, collector_number, riftbound_id
	`
	return scanCardRows(ctx, s.db, q, name)
}

// SearchCardsByName returns cards whose name OR clean_name contains the
// query as a literal substring (case-insensitive, LIKE wildcards escaped).
// Results are sorted by name. limit <= 0 means no limit.
func (s *Store) SearchCardsByName(ctx context.Context, query string, limit int) ([]*CardRow, error) {
	pattern := escapeLikePattern(query)
	q := `
		SELECT ` + cardSelectCols + `
		FROM cards
		WHERE name COLLATE NOCASE LIKE ? ESCAPE '\'
		   OR clean_name COLLATE NOCASE LIKE ? ESCAPE '\'
		ORDER BY name
	`
	args := []any{pattern, pattern}
	if limit > 0 {
		q += " LIMIT ?"
		args = append(args, limit)
	}
	return scanCardRows(ctx, s.db, q, args...)
}

// ListCardNames returns all distinct card names sorted alphabetically.
func (s *Store) ListCardNames(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT DISTINCT name FROM cards ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, n)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return out, nil
}

// CountCards returns the number of cards currently in the store.
func (s *Store) CountCards(ctx context.Context) (int, error) {
	var n int
	err := s.db.QueryRowContext(ctx, `SELECT COUNT(1) FROM cards`).Scan(&n)
	return n, err
}

// GetRandomCard returns one card chosen uniformly at random from the
// store, or sql.ErrNoRows if the store is empty.
func (s *Store) GetRandomCard(ctx context.Context) (*CardRow, error) {
	const q = `SELECT ` + cardSelectCols + ` FROM cards ORDER BY RANDOM() LIMIT 1`
	return scanCardRow(s.db.QueryRowContext(ctx, q))
}

// --- list / search --------------------------------------------------------

// ListCardsOptions is the composable filter, sort, and pagination parameter
// set for ListCards and SearchCards.
type ListCardsOptions struct {
	SetID        string
	Type         string
	Rarity       string
	Domain       string
	Tag          string
	Energy       *int
	Might        *int
	Power        *int
	AlternateArt   *bool
	Overnumbered   *bool
	Signature      *bool
	FirstSeenSince *time.Time
	UpdatedSince   *time.Time
	Sort           string
	Dir            int
	Page           int
	Size           int
}

// ListCards returns cards matching the supplied filters, sorted and paginated.
func (s *Store) ListCards(ctx context.Context, opts ListCardsOptions) ([]*CardRow, int, error) {
	return s.queryCards(ctx, opts, "")
}

// SearchCards performs ranked FTS5 search over name, clean_name, and
// text.plain combined with all ListCardsOptions filters. Empty or
// punctuation-only queries return an empty result without error.
func (s *Store) SearchCards(ctx context.Context, query string, opts ListCardsOptions) ([]*CardRow, int, error) {
	ftsQuery := buildFTSQuery(query)
	if ftsQuery == "" {
		return []*CardRow{}, 0, nil
	}
	return s.queryCards(ctx, opts, ftsQuery)
}

func (s *Store) queryCards(ctx context.Context, opts ListCardsOptions, ftsQuery string) ([]*CardRow, int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, 0, fmt.Errorf("begin read tx: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	fromClause := "FROM cards c"
	var where []string
	var args []any

	if ftsQuery != "" {
		fromClause = "FROM cards_fts JOIN cards c ON c.riftbound_id = cards_fts.riftbound_id"
		where = append(where, "cards_fts MATCH ?")
		args = append(args, ftsQuery)
	}

	if opts.SetID != "" {
		where = append(where, "c.set_id = ? COLLATE NOCASE")
		args = append(args, opts.SetID)
	}
	if opts.Type != "" {
		where = append(where, "json_extract(c.payload, '$.classification.type') = ? COLLATE NOCASE")
		args = append(args, opts.Type)
	}
	if opts.Rarity != "" {
		where = append(where, "json_extract(c.payload, '$.classification.rarity') = ? COLLATE NOCASE")
		args = append(args, opts.Rarity)
	}
	if opts.Domain != "" {
		where = append(where, "EXISTS (SELECT 1 FROM json_each(json_extract(c.payload, '$.classification.domain')) WHERE value = ? COLLATE NOCASE)")
		args = append(args, opts.Domain)
	}
	if opts.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM json_each(json_extract(c.payload, '$.tags')) WHERE value = ? COLLATE NOCASE)")
		args = append(args, opts.Tag)
	}
	if opts.Energy != nil {
		where = append(where, "json_extract(c.payload, '$.attributes.energy') = ?")
		args = append(args, *opts.Energy)
	}
	if opts.Might != nil {
		where = append(where, "json_extract(c.payload, '$.attributes.might') = ?")
		args = append(args, *opts.Might)
	}
	if opts.Power != nil {
		where = append(where, "json_extract(c.payload, '$.attributes.power') = ?")
		args = append(args, *opts.Power)
	}
	if opts.AlternateArt != nil {
		where = append(where, "json_extract(c.payload, '$.metadata.alternate_art') = ?")
		args = append(args, boolToSQLiteInt(*opts.AlternateArt))
	}
	if opts.Overnumbered != nil {
		where = append(where, "json_extract(c.payload, '$.metadata.overnumbered') = ?")
		args = append(args, boolToSQLiteInt(*opts.Overnumbered))
	}
	if opts.Signature != nil {
		where = append(where, "json_extract(c.payload, '$.metadata.signature') = ?")
		args = append(args, boolToSQLiteInt(*opts.Signature))
	}
	if opts.FirstSeenSince != nil {
		where = append(where, "c.first_seen_at IS NOT NULL AND c.first_seen_at >= ?")
		args = append(args, opts.FirstSeenSince.UTC().Format(time.RFC3339))
	}
	if opts.UpdatedSince != nil {
		where = append(where, "c.updated_at IS NOT NULL AND c.updated_at >= ?")
		args = append(args, opts.UpdatedSince.UTC().Format(time.RFC3339))
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = " WHERE " + strings.Join(where, " AND ")
	}

	var total int
	countQuery := "SELECT COUNT(1) " + fromClause + whereClause
	if err := tx.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		return nil, 0, err
	}

	_, size, offset := NormalizePagination(opts.Page, opts.Size)

	orderBy := orderClauseFor(opts.Sort, opts.Dir, ftsQuery != "", opts.FirstSeenSince != nil, opts.UpdatedSince != nil)
	query := "SELECT " + cardSelectColsAliased + " " +
		fromClause + whereClause + " ORDER BY " + orderBy + " LIMIT ? OFFSET ?"
	args = append(args, size, offset)

	rows, err := scanCardRows(ctx, tx, query, args...)
	if err != nil {
		return nil, 0, err
	}
	if err := tx.Commit(); err != nil {
		return nil, 0, fmt.Errorf("commit read tx: %w", err)
	}
	return rows, total, nil
}

func boolToSQLiteInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func orderClauseFor(sortField string, dir int, hasFTS, hasFirstSeenSince, hasUpdatedSince bool) string {
	direction := "ASC"
	if dir == -1 {
		direction = "DESC"
	}
	switch sortField {
	case "collector_number":
		return "c.collector_number " + direction + ", c.riftbound_id ASC"
	case "set_id":
		return "c.set_id " + direction + ", c.collector_number ASC, c.riftbound_id ASC"
	case "name":
		return "c.name " + direction + ", c.riftbound_id ASC"
	default:
		if hasFTS {
			// Lower bm25 score indicates a stronger match; weight name and
			// clean_name above plain_text.
			if dir == -1 {
				return "bm25(cards_fts, 0.0, 10.0, 8.0, 1.0) DESC, c.name DESC, c.riftbound_id DESC"
			}
			return "bm25(cards_fts, 0.0, 10.0, 8.0, 1.0) ASC, c.name ASC, c.riftbound_id ASC"
		}
		if hasFirstSeenSince {
			return "c.first_seen_at DESC, c.name ASC, c.riftbound_id ASC"
		}
		if hasUpdatedSince {
			return "c.updated_at DESC, c.name ASC, c.riftbound_id ASC"
		}
		return "c.name " + direction + ", c.riftbound_id ASC"
	}
}

// buildFTSQuery converts arbitrary user search input into a safe FTS5 MATCH
// expression with prefix matching and implicit AND semantics. Punctuation,
// quotes, hyphens, and FTS5 operators are neutralized so malformed queries
// never trigger SQLite syntax errors.
func buildFTSQuery(raw string) string {
	words := strings.Fields(raw)
	if len(words) == 0 {
		return ""
	}
	var clauses []string
	for _, w := range words {
		parts := splitAlnumTokens(w)
		if len(parts) == 0 {
			continue
		}
		if len(parts) > 1 && hasIntraWordMark(w) {
			joined := strings.Join(parts, "")
			quotedParts := make([]string, len(parts))
			for i, p := range parts {
				quotedParts[i] = ftsPrefixTerm(p)
			}
			clauses = append(clauses, "("+ftsPrefixTerm(joined)+" OR ("+strings.Join(quotedParts, " ")+"))")
			continue
		}
		for _, p := range parts {
			clauses = append(clauses, ftsPrefixTerm(p))
		}
	}
	return strings.Join(clauses, " ")
}

func splitAlnumTokens(s string) []string {
	var tokens []string
	var b strings.Builder
	flush := func() {
		if b.Len() > 0 {
			tokens = append(tokens, b.String())
			b.Reset()
		}
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		} else {
			flush()
		}
	}
	flush()
	return tokens
}

func hasIntraWordMark(s string) bool {
	return strings.ContainsAny(s, "'’‐‑")
}

func ftsPrefixTerm(token string) string {
	escaped := strings.ReplaceAll(token, `"`, `""`)
	return `"` + escaped + `"*`
}

// --- distinct values for /index/* ---------------------------------------

// DistinctStringField returns the sorted distinct non-null values of an
// allowlisted JSON string field across all cards.
func (s *Store) DistinctStringField(ctx context.Context, field CardStringField) ([]string, error) {
	var query string
	switch field {
	case CardFieldType:
		query = `SELECT DISTINCT json_extract(payload, '$.classification.type') AS v FROM cards WHERE json_extract(payload, '$.classification.type') IS NOT NULL ORDER BY 1`
	case CardFieldSupertype:
		query = `SELECT DISTINCT json_extract(payload, '$.classification.supertype') AS v FROM cards WHERE json_extract(payload, '$.classification.supertype') IS NOT NULL ORDER BY 1`
	case CardFieldRarity:
		query = `SELECT DISTINCT json_extract(payload, '$.classification.rarity') AS v FROM cards WHERE json_extract(payload, '$.classification.rarity') IS NOT NULL ORDER BY 1`
	case CardFieldArtist:
		query = `SELECT DISTINCT json_extract(payload, '$.media.artist') AS v FROM cards WHERE json_extract(payload, '$.media.artist') IS NOT NULL ORDER BY 1`
	default:
		return nil, fmt.Errorf("unsupported card string field %d", field)
	}
	return s.queryDistinctStrings(ctx, query)
}

// DistinctIntField returns the sorted distinct integer values of an
// allowlisted JSON field across all cards.
func (s *Store) DistinctIntField(ctx context.Context, field CardIntField) ([]int, error) {
	var query string
	switch field {
	case CardFieldEnergy:
		query = `SELECT DISTINCT json_extract(payload, '$.attributes.energy') AS v FROM cards WHERE json_extract(payload, '$.attributes.energy') IS NOT NULL AND json_type(json_extract(payload, '$.attributes.energy')) = 'integer' ORDER BY 1`
	case CardFieldMight:
		query = `SELECT DISTINCT json_extract(payload, '$.attributes.might') AS v FROM cards WHERE json_extract(payload, '$.attributes.might') IS NOT NULL AND json_type(json_extract(payload, '$.attributes.might')) = 'integer' ORDER BY 1`
	case CardFieldPower:
		query = `SELECT DISTINCT json_extract(payload, '$.attributes.power') AS v FROM cards WHERE json_extract(payload, '$.attributes.power') IS NOT NULL AND json_type(json_extract(payload, '$.attributes.power')) = 'integer' ORDER BY 1`
	default:
		return nil, fmt.Errorf("unsupported card int field %d", field)
	}
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	var out []int
	for rows.Next() {
		var n sql.NullInt64
		if err := rows.Scan(&n); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if n.Valid {
			out = append(out, int(n.Int64))
		}
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return out, nil
}

// DistinctArrayField returns the sorted distinct values of an allowlisted
// JSON array field, unnested.
func (s *Store) DistinctArrayField(ctx context.Context, field CardArrayField) ([]string, error) {
	var query string
	switch field {
	case CardFieldDomains:
		query = `SELECT DISTINCT value FROM cards, json_each(json_extract(payload, '$.classification.domain')) WHERE json_extract(payload, '$.classification.domain') IS NOT NULL ORDER BY 1`
	case CardFieldTags:
		query = `SELECT DISTINCT value FROM cards, json_each(json_extract(payload, '$.tags')) WHERE json_extract(payload, '$.tags') IS NOT NULL ORDER BY 1`
	default:
		return nil, fmt.Errorf("unsupported card array field %d", field)
	}
	return s.queryDistinctStrings(ctx, query)
}

var keywordTokenRE = regexp.MustCompile(`\[([A-Za-z][A-Za-z0-9' -]{0,40})\]`)

// ListKeywords extracts sorted distinct [Keyword] tokens found in cards'
// text.plain rules text (the convention documented in
// docs/research/playriftbound-card-gallery.md).
func (s *Store) ListKeywords(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT json_extract(payload, '$.text.plain')
		FROM cards
		WHERE json_extract(payload, '$.text.plain') LIKE '%[%]%'
	`)
	if err != nil {
		return nil, err
	}
	seen := make(map[string]struct{})
	for rows.Next() {
		var text sql.NullString
		if err := rows.Scan(&text); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if !text.Valid {
			continue
		}
		for _, m := range keywordTokenRE.FindAllStringSubmatch(text.String, -1) {
			kw := strings.TrimSpace(m[1])
			if kw != "" {
				seen[kw] = struct{}{}
			}
		}
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(seen))
	for kw := range seen {
		out = append(out, kw)
	}
	sort.Strings(out)
	return out, nil
}

func (s *Store) queryDistinctStrings(ctx context.Context, query string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, query)
	if err != nil {
		return nil, err
	}
	var out []string
	for rows.Next() {
		var val sql.NullString
		if err := rows.Scan(&val); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if val.Valid {
			out = append(out, val.String)
		}
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return out, nil
}

func scanCardRows(ctx context.Context, queryer sqlQueryer, q string, args ...any) ([]*CardRow, error) {
	rows, err := queryer.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	var out []*CardRow
	for rows.Next() {
		row, err := scanCardRow(rows)
		if err != nil {
			_ = rows.Close()
			return nil, err
		}
		out = append(out, row)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	return out, nil
}

// rowScanner is satisfied by both *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanCardRow(s rowScanner) (*CardRow, error) {
	var (
		row        CardRow
		publicCode sql.NullString
	)
	if err := s.Scan(&row.RiftboundID, &publicCode, &row.SetID, &row.CollectorNumber, &row.Name, &row.CleanName, &row.Payload); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, sql.ErrNoRows
		}
		return nil, err
	}
	if publicCode.Valid {
		row.PublicCode = publicCode.String
	}
	return &row, nil
}
