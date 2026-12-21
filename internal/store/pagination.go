package store

// DefaultPageSize and MaxPageSize define the canonical list pagination limits.
const (
	DefaultPage     = 1
	DefaultPageSize = 50
	MaxPageSize     = 100
)

// NormalizePagination applies the common list defaults (page 1, size 50,
// max 100) and calculates a safe offset. An absurdly large page produces an
// empty page instead of overflowing integer multiplication and wrapping to
// page 1.
func NormalizePagination(page, size int) (int, int, int) {
	if page < DefaultPage {
		page = DefaultPage
	}
	if size < 1 {
		size = DefaultPageSize
	}
	if size > MaxPageSize {
		size = MaxPageSize
	}
	maxInt := int(^uint(0) >> 1)
	offset := maxInt
	if page-1 <= maxInt/size {
		offset = (page - 1) * size
	}
	return page, size, offset
}
