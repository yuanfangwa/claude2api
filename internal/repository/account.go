package repository

import (
	"time"

	"gorm.io/gorm/clause"
)

// Account 是一条账号记录。
type Account struct {
	ID      uint              `json:"-" gorm:"primaryKey"`
	Email   string            `json:"email" gorm:"uniqueIndex;not null"`
	OrgUUID string            `json:"org_uuid" gorm:"column:org_uuid"`
	Cookies map[string]string `json:"-" gorm:"serializer:json"`
	Status  string            `json:"status,omitempty"`
	// LastError 是最近一次刷新的失败原因（后端归类后的短句，不含代理地址等敏感信息）；
	// 账号状态不是 error/expired 时为空。
	LastError        string         `json:"last_error,omitempty"`
	SubscriptionPlan string         `json:"subscription_plan"`
	ProxyGroupID     int64          `json:"proxy_group_id"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	Usage            *AccountUsage  `json:"usage" gorm:"serializer:json;type:text"`
	UsageUpdatedAt   *time.Time     `json:"usage_updated_at"`
	Models           []AccountModel `json:"models" gorm:"serializer:json;type:text"`
	ModelsUpdatedAt  *time.Time     `json:"models_updated_at"`
}

type AccountModel struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Thinking      bool   `json:"thinking"`
	ContextWindow int    `json:"context_window"`
}

// AccountUsage 保存最近一次对话返回的额度窗口。
type AccountUsage struct {
	Windows map[string]UsageWindow `json:"windows"`
}

type UsageWindow struct {
	Status      string  `json:"status"`
	ResetsAt    int64   `json:"resets_at"`
	Utilization float64 `json:"utilization"`
}

// LoadAccounts 读取全部账号。
func LoadAccounts() []Account {
	var out []Account
	if err := db.Order("id ASC").Find(&out).Error; err != nil {
		return []Account{}
	}
	return out
}

// AccountByEmail 按邮箱取账号。
func AccountByEmail(email string) *Account {
	if email == "" {
		return nil
	}
	var a Account
	if db.Where("email = ?", email).First(&a).Error != nil {
		return nil
	}
	return &a
}

// AccountsInGroup 返回指定分组的全部账号邮箱。
func AccountsInGroup(groupID int64) []string {
	if groupID <= 0 {
		return []string{}
	}
	var rows []Account
	if err := db.Where("proxy_group_id = ?", groupID).Find(&rows).Error; err != nil {
		return []string{}
	}
	emails := make([]string, 0, len(rows))
	for i := range rows {
		emails = append(emails, rows[i].Email)
	}
	return emails
}

// UpsertAccount 写入或更新账号。重新导入已有账号视为重新验证过：
// 状态随导入结果覆盖，旧的失败原因一并清掉；所属分组不动。
func UpsertAccount(a *Account) error {
	return db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "email"}},
		DoUpdates: clause.AssignmentColumns([]string{"org_uuid", "cookies", "status", "last_error", "subscription_plan", "updated_at", "models", "models_updated_at"}),
	}).Create(a).Error
}

// UpdateAccount 修改指定账号。
func UpdateAccount(email string, mutate func(*Account)) bool {
	a := AccountByEmail(email)
	if a == nil {
		return false
	}
	mutate(a)
	return db.Omit("Usage", "UsageUpdatedAt").Save(a).Error == nil
}

// UpdateAccountsProxyGroup 把一批账号改到指定分组（0 = 不分组，回全局代理），
// 返回实际更新的账号邮箱（按 ID 升序）。名单为空或库里一个都对不上时返回空。
func UpdateAccountsProxyGroup(emails []string, groupID int64) []string {
	if len(emails) == 0 {
		return nil
	}
	res := db.Model(&Account{}).
		Where("email IN ?", emails).
		Updates(map[string]any{"proxy_group_id": groupID, "updated_at": time.Now().UTC()})
	if res.Error != nil {
		return nil
	}
	var updated []string
	if err := db.Model(&Account{}).
		Where("email IN ? AND proxy_group_id = ?", emails, groupID).
		Order("id ASC").
		Pluck("email", &updated).Error; err != nil {
		return nil
	}
	return updated
}

// UpdateAccountUsage 只更新额度，避免与账号刷新互相覆盖。
func UpdateAccountUsage(email string, usage *AccountUsage, capturedAt time.Time) error {
	return db.Model(&Account{}).
		Where("email = ? AND (usage_updated_at IS NULL OR usage_updated_at < ?)", email, capturedAt).
		Select("Usage", "UsageUpdatedAt").
		UpdateColumns(&Account{Usage: usage, UsageUpdatedAt: &capturedAt}).Error
}

// DeleteAccount 删除账号。
func DeleteAccount(email string) int {
	res := db.Where("email = ?", email).Delete(&Account{})
	if res.Error != nil {
		return 0
	}
	return int(res.RowsAffected)
}

// GroupName 返回账号所在代理组的组名快照文案：全局池="全局"，组已删=空串（UI 显示 —）。
// 事件审计在账号删除前用它落组名，service/handler 共用这一处解析。
func (a Account) GroupName() string {
	if a.ProxyGroupID == 0 {
		return "全局"
	}
	if g, ok := ProxyGroupByID(a.ProxyGroupID); ok {
		return g.Name
	}
	return ""
}

// DeleteAccountsByStatus 按状态删除账号，返回被删的账号对象（含删除时刻的组归属，供审计）。
func DeleteAccountsByStatus(statuses []string) []Account {
	removed := make([]Account, 0)
	for _, a := range LoadAccounts() {
		for _, s := range statuses {
			if a.Status == s {
				if db.Where("email = ?", a.Email).Delete(&Account{}).Error == nil {
					removed = append(removed, a)
				}
				break
			}
		}
	}
	return removed
}
