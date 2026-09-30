package main

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"time"
)

type PageCursor struct {
	ID     string    `json:"id"`
	At     time.Time `json:"at"`
	Pinned bool      `json:"pinned,omitempty"`
	Order  string    `json:"order,omitempty"`
}

type PageRequest struct {
	Limit  int
	Before PageCursor
	Folder string
	Order  string
}

type ConversationPage struct {
	Items      []Conversation `json:"items"`
	NextCursor string         `json:"nextCursor,omitempty"`
}

func pageOptions(options []PageRequest) PageRequest {
	page := PageRequest{Limit: 50, Order: "newest"}
	if len(options) > 0 {
		page = options[0]
	}
	if page.Limit <= 0 || page.Limit > 100 {
		page.Limit = 50
	}
	if page.Order == "" || page.Order == "pinned" {
		page.Order = "newest"
	}
	return page
}

func parsePage(query url.Values) (PageRequest, error) {
	page := pageOptions(nil)
	page.Folder = query.Get("folder")
	if value := query.Get("order"); value != "" {
		if value != "newest" && value != "oldest" && value != "pinned" {
			return page, errInvalid
		}
		page.Order = value
		if page.Order == "pinned" {
			page.Order = "newest"
		}
	}
	if value := query.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > 100 {
			return page, errInvalid
		}
		page.Limit = limit
	}
	if value := query.Get("cursor"); value != "" {
		if len(value) > 512 {
			return page, errInvalid
		}
		data, err := base64.RawURLEncoding.DecodeString(value)
		if err != nil || json.Unmarshal(data, &page.Before) != nil || page.Before.At.IsZero() ||
			len(page.Before.ID) == 0 || len(page.Before.ID) > 80 ||
			strings.IndexFunc(page.Before.ID, func(r rune) bool { return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') }) >= 0 {
			return page, errInvalid
		}
		cursorOrder := page.Before.Order
		if cursorOrder == "" || cursorOrder == "pinned" {
			cursorOrder = "newest"
		}
		if cursorOrder != page.Order {
			return page, errInvalid
		}
	}
	return page, nil
}

func encodeCursor(cursor PageCursor) string {
	data, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(data)
}

func conversationPage(items []Conversation, options PageRequest) ConversationPage {
	options = pageOptions([]PageRequest{options})
	page := ConversationPage{Items: items}
	if len(items) > options.Limit {
		page.Items = items[:options.Limit]
		last := page.Items[options.Limit-1]
		page.NextCursor = encodeCursor(PageCursor{ID: last.ID, At: last.Updated, Pinned: last.Pinned, Order: options.Order})
	}
	return page
}

func beforeCursor(at time.Time, id string, cursor PageCursor) bool {
	return cursor.ID == "" || at.Before(cursor.At) || at.Equal(cursor.At) && id < cursor.ID
}

func afterCursor(at time.Time, id string, cursor PageCursor) bool {
	return cursor.ID == "" || at.After(cursor.At) || at.Equal(cursor.At) && id > cursor.ID
}
