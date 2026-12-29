package silo

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strconv"
)

// ErrCollectionGone means Silo answered 404 for a collection (it was
// deleted, or the item is not in it).
var ErrCollectionGone = errors.New("silo: collection not found")

// Collection is a personal collection of a profile.
type Collection struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CollectionType string `json:"collection_type"`
	ProfileID      string `json:"profile_id"`
	ItemCount      int    `json:"item_count"`
}

func goneOn404(err error) error {
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Status == http.StatusNotFound {
		return ErrCollectionGone
	}
	return err
}

// Collections lists the profile's own collections (not those other profiles
// share with it).
func (c *Client) Collections(ctx context.Context, profileID string) ([]Collection, error) {
	var out struct {
		Items []Collection `json:"items"`
	}
	if err := c.do(ctx, http.MethodGet, "/api/v2/collections", profileID, nil, nil, &out); err != nil {
		return nil, err
	}
	own := out.Items[:0]
	for _, col := range out.Items {
		if col.ProfileID == profileID {
			own = append(own, col)
		}
	}
	return own, nil
}

// CreateCollection creates a manual collection. Not idempotent: never retry
// after an unclear answer.
func (c *Client) CreateCollection(ctx context.Context, profileID, name, description string) (Collection, error) {
	var out Collection
	body := map[string]any{"name": name, "description": description, "collection_type": "manual"}
	err := c.do(ctx, http.MethodPost, "/api/v2/collections", profileID, nil, body, &out)
	return out, err
}

// CollectionItemIDs returns the catalog IDs (media_item_id) in a collection.
func (c *Client) CollectionItemIDs(ctx context.Context, profileID, collectionID string) (map[string]bool, error) {
	ids := map[string]bool{}
	cursor := ""
	for page := 0; page < 100; page++ {
		q := url.Values{"limit": {strconv.Itoa(200)}}
		if cursor != "" {
			q.Set("cursor", cursor)
		}
		var out struct {
			Items []struct {
				MediaItemID string `json:"media_item_id"`
			} `json:"items"`
			Page struct {
				HasMore    bool   `json:"has_more"`
				NextCursor string `json:"next_cursor"`
			} `json:"page"`
		}
		if err := c.do(ctx, http.MethodGet, "/api/v2/collections/"+url.PathEscape(collectionID)+"/items", profileID, q, nil, &out); err != nil {
			return nil, goneOn404(err)
		}
		for _, it := range out.Items {
			ids[it.MediaItemID] = true
		}
		if !out.Page.HasMore || out.Page.NextCursor == "" {
			return ids, nil
		}
		cursor = out.Page.NextCursor
	}
	return ids, nil
}

func itemPath(collectionID, itemID string) string {
	return "/api/v2/collections/" + url.PathEscape(collectionID) + "/items/" + url.PathEscape(itemID)
}

// AddCollectionItem puts a catalog title at the top of a manual collection.
func (c *Client) AddCollectionItem(ctx context.Context, profileID, collectionID, itemID string) error {
	return goneOn404(c.do(ctx, http.MethodPut, itemPath(collectionID, itemID), profileID, nil, map[string]any{"position": 0}, nil))
}

// RemoveCollectionItem takes a title out of a manual collection.
func (c *Client) RemoveCollectionItem(ctx context.Context, profileID, collectionID, itemID string) error {
	return goneOn404(c.do(ctx, http.MethodDelete, itemPath(collectionID, itemID), profileID, nil, nil, nil))
}
