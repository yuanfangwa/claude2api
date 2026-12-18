package repository

import "errors"

// AccountEvent 是一条账号事件审计记录。移除与状态变化都留痕：账号"少了"时
// 可查到何时、因何被移除，不再只能翻容器日志。
// Action 取值：removed（被移除）/ expired（会话失效）/ error（查询失败）。
// Source 取值：refresh（刷新时自动）/ manual（人工操作）。
type AccountEvent struct {
	ID int64 `json:"id" gorm:"primaryKey"`
	// Email 带索引：写记录前要按账号取最新一条做去重，每个失败账号每个巡检周期查一次。
	Email  string `json:"email" gorm:"not null;default:'';index"`
	Action string `json:"action" gorm:"not null;default:''"`
	Reason string `json:"reason" gorm:"not null;default:''"`
	Source string `json:"source" gorm:"not null;default:''"`
	// GroupName 是事件发生时账号所在代理组的组名快照（"全局"=全局池，空串=组已删/未记录）。
	// 组会被删除或改名，存 ID 会成孤儿；审计是不可变历史，存快照组名自解释。
	GroupName string `json:"group_name" gorm:"not null;default:''"`
	// CreatedAt 是事件发生时刻（UTC 字符串）。
	CreatedAt string `json:"created_at" gorm:"not null;default:''"`
}

// TableName 指定表名。
func (AccountEvent) TableName() string {
	return "account_events"
}

// InsertAccountEvent 追加一条审计记录。时间由服务端统一生成，忽略调用方传入值。
func InsertAccountEvent(e *AccountEvent) error {
	if e == nil {
		return errors.New("事件为空")
	}
	if e.Email == "" || e.Action == "" {
		return errors.New("审计记录缺少账号或事件类型")
	}
	e.CreatedAt = nowUTC()
	return db.Create(e).Error
}

// ListAccountEvents 返回最新的事件（新在前），limit 须为正。
func ListAccountEvents(limit int) []AccountEvent {
	if limit <= 0 {
		limit = 200
	}
	out := make([]AccountEvent, 0, limit)
	if err := db.Order("id DESC").Limit(limit).Find(&out).Error; err != nil {
		return []AccountEvent{}
	}
	return out
}

// LatestAccountEvent 返回指定账号最新的一条事件；没有记录时返回 nil。
func LatestAccountEvent(email string) *AccountEvent {
	if email == "" {
		return nil
	}
	var e AccountEvent
	if err := db.Where("email = ?", email).Order("id DESC").First(&e).Error; err != nil {
		return nil
	}
	return &e
}
