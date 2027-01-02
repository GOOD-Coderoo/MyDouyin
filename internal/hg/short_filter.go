package hg

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"strconv"
	"strings"

	"github.com/beilunyang/openhongguo/sdk"

	"douyin/internal/hg/hgsign"
)

const shortFilterPath = "/reading/distribution/category/landpage/v1/"

// The SDK drops its s1 cursor on an empty page or a stalled next_offset,
// even when the server says has_more. Keep the query, session and filter_ids.
type shortFilterCursor struct {
	Offset     int                 `json:"o"`
	Seen       []string            `json:"s,omitempty"`
	Session    string              `json:"x,omitempty"`
	Selections map[string][]string `json:"q,omitempty"`
}

func (c *Client) shortFilterPage(ctx context.Context, query sdk.ShortFilterQuery) (Page[Series], error) {
	cur := shortFilterCursor{Selections: query.Selections}
	if query.Cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(query.Cursor, "s1."))
		if err != nil || json.Unmarshal(raw, &cur) != nil {
			return Page[Series]{}, errors.New("hg: invalid category cursor")
		}
	}
	seen := make(map[string]bool, len(cur.Seen))
	for _, id := range cur.Seen {
		seen[id] = true
	}
	ctx, capture := withRawCapture(ctx, shortFilterPath)
	for range 5 {
		page, err := c.sdkClient().ShortFilter(ctx, query)
		if err != nil && !errors.Is(err, sdk.ErrContentUnavailable) {
			return Page[Series]{}, err
		}
		var out Page[Series]
		count := 0
		if page != nil {
			count = len(page.Items)
			for _, item := range mapSeriesSummaries(page.Items) {
				if !seen[item.ID] {
					seen[item.ID] = true
					cur.Seen = append(cur.Seen, item.ID)
					out.Items = append(out.Items, item)
				}
			}
			if !page.HasMore || (page.Cursor != "" && len(out.Items) > 0) {
				out.Cursor, out.HasMore = page.Cursor, page.HasMore
				return out, nil
			}
		}
		var response struct {
			Data struct {
				More    bool            `json:"has_more"`
				Next    int             `json:"next_offset"`
				Session json.RawMessage `json:"session_id"`
			} `json:"data"`
		}
		if err := json.Unmarshal(capture.bytes(), &response); err != nil {
			return out, err
		}
		if !response.Data.More {
			return out, nil
		}
		if session := strings.Trim(string(response.Data.Session), `"`); session != "" {
			cur.Session = session
		}
		if response.Data.Next > cur.Offset {
			cur.Offset = response.Data.Next
		} else {
			cur.Offset += max(1, count)
		}
		raw, err := json.Marshal(cur)
		if err != nil {
			return out, err
		}
		query.Cursor = "s1." + base64.RawURLEncoding.EncodeToString(raw)
		if len(out.Items) > 0 {
			out.Cursor, out.HasMore = query.Cursor, true
			return out, nil
		}
	}
	return Page[Series]{}, errors.New("红果分类连续返回空页或重复内容，请重试")
}

type shortFilterPicksKey struct{}

// withShortFilterPicks has the 分类 request sent under ctx select picks.
func withShortFilterPicks(ctx context.Context, picks map[string][]string) context.Context {
	return context.WithValue(ctx, shortFilterPicksKey{}, picks)
}

// applyShortFilterPicks returns req, or for a 分类 request under
// withShortFilterPicks a copy that selects the picks.
func applyShortFilterPicks(ctx context.Context, req *sdk.Request) (*sdk.Request, error) {
	picks, _ := ctx.Value(shortFilterPicksKey{}).(map[string][]string)
	base, _, _ := strings.Cut(req.URL, "?")
	if len(picks) == 0 || !strings.HasSuffix(base, shortFilterPath) {
		return req, nil
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(req.Body, &body); err != nil {
		return nil, fmt.Errorf("hg: short filter body: %w", err)
	}
	items := map[string][]string{}
	if err := json.Unmarshal(body["select_items"], &items); err != nil {
		return nil, fmt.Errorf("hg: short filter select_items: %w", err)
	}
	maps.Copy(items, picks)
	var err error
	if body["select_items"], err = json.Marshal(items); err != nil {
		return nil, err
	}
	wire, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return resign(req, shortFilterPath, wire)
}

// resign is req, a POST to path, with the body wire, signed again as the
// signature covers the body.
func resign(req *sdk.Request, path string, wire []byte) (*sdk.Request, error) {
	base, rawQuery, _ := strings.Cut(req.URL, "?")
	// The query goes out in the order the SDK wrote it; signing adds the
	// two time fields again.
	var pairs [][2]string
	values := map[string]string{}
	for part := range strings.SplitSeq(rawQuery, "&") {
		k, v, _ := strings.Cut(part, "=")
		k, err := url.QueryUnescape(k)
		if err != nil {
			return nil, err
		}
		if v, err = url.QueryUnescape(v); err != nil {
			return nil, err
		}
		values[k] = v
		if k != "ts" && k != "_rticket" {
			pairs = append(pairs, [2]string{k, v})
		}
	}
	ticket, err := strconv.ParseInt(values["_rticket"], 10, 64)
	if err != nil {
		return nil, fmt.Errorf("hg: request ticket: %w", err)
	}
	query, signed := hgsign.SignPOST(path, pairs, ticket, values["device_id"], values["version_name"], wire, nil)
	out := *req
	out.URL, out.Body = base+"?"+query, wire
	out.Headers = maps.Clone(req.Headers)
	maps.Copy(out.Headers, signed)
	return &out, nil
}
