// Package domain is part of the entitlement module: who may watch which
// title.
package domain

// Source says where a right comes from.
type Source string

const (
	// SourceFreeOffer is taken when a viewer starts a free title; it
	// counts only while the title stays free.
	SourceFreeOffer Source = "free_offer"
	// SourceAdmin is granted by staff (later PR); it ignores the switch.
	SourceAdmin Source = "admin"
)
