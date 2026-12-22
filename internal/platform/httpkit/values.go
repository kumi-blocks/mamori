package httpkit

import (
	"time"

	"github.com/kumi-blocks/libs/kumi-core/go/page"
)

// PageInfo is the page object of every list.
type PageInfo struct {
	HasMore    bool    `json:"has_more"`
	NextCursor *string "json:\"next_cursor,omitempty\" doc:\"Present when `has_more` is true\""
}

func ToPageInfo(info page.Info) PageInfo {
	return PageInfo{HasMore: info.HasMore, NextCursor: info.NextCursor}
}

// ToTimestamp is a moment as the API answers it: UTC, in milliseconds.
func ToTimestamp(t time.Time) time.Time {
	return t.UTC().Truncate(time.Millisecond)
}

// ToOptional is nil for the zero value, so that the field is absent from the answer.
func ToOptional[T comparable](value T) *T {
	var zero T
	if value == zero {
		return nil
	}
	return &value
}
