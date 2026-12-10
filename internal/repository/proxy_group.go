package repository

import (
	"errors"
	"net/url"
	"strings"

	"gorm.io/gorm"
)

// ProxyGroup 是一个出口分组：组内账号经该组的代理出站。
// 注意 Enabled 不能加 gorm default:true 标签——否则 false 零值会被跳过、
// 数据库默认值 1 生效，停用组会静默变回启用。
type ProxyGroup struct {
	ID        int64  `json:"id" gorm:"primaryKey"`
	Name      string `json:"name" gorm:"uniqueIndex;not null"`
	ProxyURL  string `json:"proxy_url" gorm:"not null;default:''"`
	Enabled   bool   `json:"enabled" gorm:"not null"`
	Note      string `json:"note" gorm:"not null;default:''"`
	CreatedAt string `json:"created_at" gorm:"not null;default:''"`
	// Region 是最近一次实测的出口国家码（ISO 3166-1 alpha-2），空表示未检测。
	Region string `json:"region" gorm:"not null;default:''"`
	// BlockedReason 非空表示该组被系统限制：组内账号不参与调度、刷新与均分。
	// 启用开关（Enabled）归用户，受限状态归系统，两者相互独立。
	BlockedReason string `json:"blocked_reason" gorm:"not null;default:''"`
}

// TableName 指定表名。
func (ProxyGroup) TableName() string {
	return "proxy_groups"
}

// proxySchemes 允许的代理协议（tls-client SetProxy 支持范围）。
var proxySchemes = map[string]bool{
	"http": true, "https": true,
	"socks4": true, "socks4a": true, "socks5": true, "socks5h": true,
}

// NormalizeProxyGroup 校验组名与代理地址。
// 代理地址必填且协议受限；`{sid}` 占位符最多一个（按账号派生 sticky 会话）。
func NormalizeProxyGroup(name, proxyURL string) error {
	if strings.TrimSpace(name) == "" {
		return errors.New("分组名称不能为空")
	}
	u := strings.TrimSpace(proxyURL)
	if u == "" {
		return errors.New("代理地址不能为空")
	}
	parsed, err := url.Parse(u)
	if err != nil {
		return errors.New("代理地址格式无效")
	}
	if !proxySchemes[strings.ToLower(parsed.Scheme)] {
		return errors.New("代理地址仅支持 http/https/socks4/socks4a/socks5/socks5h 协议")
	}
	if parsed.Host == "" {
		return errors.New("代理地址缺少主机")
	}
	opens, closes := strings.Count(u, "{"), strings.Count(u, "}")
	if opens != closes {
		return errors.New("代理地址占位符花括号不配对")
	}
	if opens > 0 && (opens > 1 || !strings.Contains(u, "{sid}")) {
		return errors.New("代理地址仅支持一个 {sid} 占位符")
	}
	return nil
}

// ListProxyGroups 返回全部出口分组（按 ID 升序）。
func ListProxyGroups() []ProxyGroup {
	var out []ProxyGroup
	if err := db.Order("id ASC").Find(&out).Error; err != nil {
		return []ProxyGroup{}
	}
	return out
}

// ProxyGroupByID 按 ID 取分组。
func ProxyGroupByID(id int64) (ProxyGroup, bool) {
	if id <= 0 {
		return ProxyGroup{}, false
	}
	var g ProxyGroup
	if db.First(&g, id).Error != nil {
		return ProxyGroup{}, false
	}
	return g, true
}

// UpsertProxyGroup 插入或更新分组；ID 为 0 时插入并回填 ID。
func UpsertProxyGroup(g *ProxyGroup) error {
	if err := NormalizeProxyGroup(g.Name, g.ProxyURL); err != nil {
		return err
	}
	g.Name = strings.TrimSpace(g.Name)
	g.ProxyURL = strings.TrimSpace(g.ProxyURL)
	if g.ID == 0 {
		g.CreatedAt = nowUTC()
		return db.Create(g).Error
	}
	var existing ProxyGroup
	if db.First(&existing, g.ID).Error != nil {
		return errors.New("分组不存在")
	}
	// 只更新可编辑字段：创建时间、实测地区与受限状态不被编辑接口清掉。
	existing.Name, existing.ProxyURL, existing.Enabled, existing.Note = g.Name, g.ProxyURL, g.Enabled, g.Note
	if err := db.Save(&existing).Error; err != nil {
		return err
	}
	*g = existing
	return nil
}

// BlockedProxyGroupIDs 返回受限分组（blocked_reason 非空）的 ID 集合。
func BlockedProxyGroupIDs() map[int64]bool {
	var ids []int64
	if err := db.Model(&ProxyGroup{}).Where("blocked_reason <> ''").Pluck("id", &ids).Error; err != nil {
		return map[int64]bool{}
	}
	out := make(map[int64]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out
}

// DeleteProxyGroup 删除分组并解绑组内账号（单事务，避免脏绑定）。
func DeleteProxyGroup(id int64) error {
	return db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&Account{}).Where("proxy_group_id = ?", id).Update("proxy_group_id", 0).Error; err != nil {
			return err
		}
		return tx.Delete(&ProxyGroup{}, id).Error
	})
}

// UpdateProxyGroup 修改指定分组（不触发名称唯一性校验，调用方保证）。
func UpdateProxyGroup(id int64, mutate func(*ProxyGroup)) bool {
	g, ok := ProxyGroupByID(id)
	if !ok {
		return false
	}
	mutate(&g)
	return db.Save(&g).Error == nil
}

// CountAccountsByGroup 统计各分组的绑定账号数（未分组不计入）。
func CountAccountsByGroup() map[int64]int {
	out := map[int64]int{}
	var rows []struct {
		ProxyGroupID int64
		Count        int64
	}
	if err := db.Model(&Account{}).
		Select("proxy_group_id, COUNT(*) as count").
		Where("proxy_group_id > 0").
		Group("proxy_group_id").
		Scan(&rows).Error; err != nil {
		return out
	}
	for _, r := range rows {
		out[r.ProxyGroupID] = int(r.Count)
	}
	return out
}
