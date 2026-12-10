package ddns

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
)

// GroupRecord is a single Cloudflare DNS record; callers must not infer its
// ownership from its position in a list.
type GroupRecord struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Type    string `json:"type"`
	Content string `json:"content"`
	TTL     int    `json:"ttl"`
	Proxied bool   `json:"proxied"`
}

type GroupBinding struct {
	RecordID string
	Address  string
}

// GroupRecords retrieves every page; ignoring later pages can turn an existing
// record into an unsafe duplicate creation.
func (c *Client) GroupRecords(ctx context.Context, cfg Config, zone, kind string) ([]GroupRecord, error) {
	if !zoneID.MatchString(zone) || (kind != "A" && kind != "AAAA") {
		return nil, errors.New("Cloudflare 区域或记录类型无效")
	}
	var all []GroupRecord
	for page := 1; page <= 100; page++ {
		query := url.Values{"type": {kind}, "name": {cfg.RecordName}, "per_page": {"100"}, "page": {strconv.Itoa(page)}}
		var records []GroupRecord
		if err := c.request(ctx, "GET", "/zones/"+zone+"/dns_records?"+query.Encode(), cfg.Token, nil, &records); err != nil {
			return nil, err
		}
		for _, record := range records {
			addr, err := netip.ParseAddr(record.Content)
			if !zoneID.MatchString(record.ID) || record.Type != kind ||
				!strings.EqualFold(strings.TrimSuffix(record.Name, "."), cfg.RecordName) ||
				err != nil || addr.Is4In6() || addr.Is6() != (kind == "AAAA") {
				return nil, errors.New("Cloudflare DNS 记录不匹配")
			}
			record.Content = addr.String()
			all = append(all, record)
		}
		if len(records) < 100 {
			return all, nil
		}
	}
	return nil, errors.New("Cloudflare 同名记录过多，未执行更新")
}

// SyncGroupMember changes only the DNS record bound to this member. A record
// still used by another member is protected, even if both members are moving.
func (c *Client) SyncGroupMember(ctx context.Context, cfg Config, zone, kind, desired string, previous GroupBinding, records []GroupRecord, protectedIDs, protectedAddresses map[string]bool) (GroupBinding, []GroupRecord, bool, error) {
	addr, err := netip.ParseAddr(desired)
	if err != nil || addr.Is4In6() || addr.Is6() != (kind == "AAAA") || !cfg.AllowsAddress(addr, kind == "AAAA") {
		return previous, records, false, errors.New("节点 IP 地址无效")
	}
	desired = addr.String()
	var old *GroupRecord
	var matching []GroupRecord
	for i := range records {
		rec := &records[i]
		if rec.ID == previous.RecordID && previous.RecordID != "" {
			old = rec
		}
		if rec.Content == desired {
			matching = append(matching, *rec)
		}
	}
	if previous.RecordID != "" && !zoneID.MatchString(previous.RecordID) {
		return previous, records, false, errors.New("已绑定的 DNS 记录 ID 无效")
	}
	if old != nil && old.Content != previous.Address && old.Content != desired {
		return previous, records, false, errors.New("已绑定的 DNS 记录被外部修改，请检查后重新绑定")
	}
	if len(matching) > 1 {
		return previous, records, false, errors.New("相同 IP 存在多条 DNS 记录，请先检查")
	}
	if len(matching) == 1 && matching[0].Proxied {
		return previous, records, false, errors.New("目标 DNS 记录启用了代理，请改为仅 DNS")
	}
	if old != nil && old.Proxied {
		return previous, records, false, errors.New("已绑定的 DNS 记录启用了代理，请改为仅 DNS")
	}
	path := "/zones/" + zone + "/dns_records"
	if len(matching) == 1 {
		target := matching[0]
		changed := false
		if old != nil && old.ID != target.ID && old.Content != desired && !protectedIDs[old.ID] && !protectedAddresses[old.Content] {
			if err := c.request(ctx, "DELETE", path+"/"+old.ID, cfg.Token, nil, nil); err != nil {
				return previous, records, false, err
			}
			filtered := make([]GroupRecord, 0, len(records)-1)
			for _, record := range records {
				if record.ID != old.ID {
					filtered = append(filtered, record)
				}
			}
			records, changed = filtered, true
		}
		return GroupBinding{RecordID: target.ID, Address: desired}, records, changed, nil
	}
	if old != nil && old.Content == previous.Address && !protectedIDs[old.ID] && !protectedAddresses[old.Content] {
		if err := c.request(ctx, "PATCH", path+"/"+old.ID, cfg.Token, map[string]any{"content": desired}, nil); err != nil {
			return previous, records, false, err
		}
		for i := range records {
			if records[i].ID == old.ID {
				records[i].Content = desired
			}
		}
		return GroupBinding{RecordID: old.ID, Address: desired}, records, true, nil
	}
	var created GroupRecord
	payload := map[string]any{"type": kind, "name": cfg.RecordName, "content": desired, "ttl": cfg.TTL, "proxied": false}
	if err := c.request(ctx, "POST", path, cfg.Token, payload, &created); err != nil {
		return previous, records, false, err
	}
	if !zoneID.MatchString(created.ID) || created.Type != kind ||
		!strings.EqualFold(strings.TrimSuffix(created.Name, "."), cfg.RecordName) || created.Content != desired || created.Proxied {
		return previous, records, false, fmt.Errorf("Cloudflare 新建 DNS 记录返回无效结果")
	}
	records = append(records, created)
	return GroupBinding{RecordID: created.ID, Address: desired}, records, true, nil
}
