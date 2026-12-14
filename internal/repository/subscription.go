package repository

import (
	"errors"
)

// ErrSubscriptionNotFound 表示操作的订阅不存在。
var ErrSubscriptionNotFound = errors.New("订阅不存在")

// Subscription 是一个机场的 clash 订阅。
// URL 带机场的鉴权 token：只存在数据库里，不得进入接口响应或日志（对外用脱敏视图）。
// 名称可以为空：未命名的订阅可以有多个，所以唯一性由服务层在校验时保证。
type Subscription struct {
	ID        int64  `json:"id" gorm:"primaryKey"`
	Name      string `json:"name" gorm:"not null;default:''"`
	URL       string `json:"-" gorm:"not null"`
	CreatedAt string `json:"created_at" gorm:"not null;default:''"`
	// Nodes 与 SyncedAt 是最近一次成功拉取的结果，供列表展示；从未成功拉取过时为零值。
	Nodes    int    `json:"nodes" gorm:"not null;default:0"`
	SyncedAt string `json:"synced_at" gorm:"not null;default:''"`
}

// TableName 指定表名。
func (Subscription) TableName() string {
	return "subscriptions"
}

// ListSubscriptions 返回全部订阅（按 ID 升序，即添加顺序）。
func ListSubscriptions() []Subscription {
	var out []Subscription
	if err := db.Order("id ASC").Find(&out).Error; err != nil {
		return []Subscription{}
	}
	return out
}

// SubscriptionByID 按 ID 取订阅。
func SubscriptionByID(id int64) (Subscription, bool) {
	if id <= 0 {
		return Subscription{}, false
	}
	var s Subscription
	if db.First(&s, id).Error != nil {
		return Subscription{}, false
	}
	return s, true
}

// SubscriptionByName 按名称取订阅；空名称不做匹配。
func SubscriptionByName(name string) (Subscription, bool) {
	if name == "" {
		return Subscription{}, false
	}
	var s Subscription
	if db.Where("name = ?", name).First(&s).Error != nil {
		return Subscription{}, false
	}
	return s, true
}

// InsertSubscription 新增订阅并回填 ID 与创建时间。
func InsertSubscription(s *Subscription) error {
	s.CreatedAt = nowUTC()
	return db.Create(s).Error
}

// UpdateSubscription 修改指定订阅；订阅不存在时返回 false。
func UpdateSubscription(id int64, mutate func(*Subscription)) bool {
	s, ok := SubscriptionByID(id)
	if !ok {
		return false
	}
	mutate(&s)
	return db.Save(&s).Error == nil
}

// DeleteSubscription 删除订阅。它的托管分组不在这里删：由调用方标记受限，账号绑定保留。
func DeleteSubscription(id int64) error {
	res := db.Delete(&Subscription{}, id)
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return ErrSubscriptionNotFound
	}
	return nil
}

// AdoptManagedGroups 把没有订阅归属的托管分组（备注带指定前缀、subscription_id 为 0，
// 即旧版单订阅同步出来的）归到指定订阅名下，返回认领的分组数。
func AdoptManagedGroups(subscriptionID int64, notePrefix string) int64 {
	res := db.Model(&ProxyGroup{}).
		Where("subscription_id = 0 AND note LIKE ?", notePrefix+"%").
		Update("subscription_id", subscriptionID)
	if res.Error != nil {
		return 0
	}
	return res.RowsAffected
}
