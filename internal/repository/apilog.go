package repository

import (
	"encoding/json"

	"gorm.io/gorm"
)

// APILogAdminName 是管理密码直接调用 2api 时，日志里 api_key_name 的标记。
// 管理密码本身绝不落库，调用方身份只以这个固定标记留痕。
const APILogAdminName = "admin"

// APILogFilter 是调用日志的过滤条件；空串表示该维度不过滤。
type APILogFilter struct {
	Account string
	// APIKey 按密钥名快照做子串搜索：搜的是日志上显示的名字，密钥事后改名
	// 不影响既有日志的命中结果。
	APIKey string
}

// APILog 是 2api 调用日志。
type APILog struct {
	ID        int64  `json:"id" gorm:"primaryKey"`
	CreatedAt string `json:"created_at"`
	Endpoint  string `json:"endpoint"`
	Model     string `json:"model"`
	Account   string `json:"account"`
	// APIKeyID / APIKeyName 是调用方密钥的身份快照：ID 用于精确关联，名字是
	// 写入当时的备注（见 APIKey.LogName）。管理密码直接调用时 ID=0、名字为
	// APILogAdminName；两者皆空 = 本功能上线之前写入的历史行。
	APIKeyID       int64           `json:"api_key_id" gorm:"not null;default:0"`
	APIKeyName     string          `json:"api_key_name" gorm:"not null;default:''"`
	Stream         bool            `json:"stream"`
	Success        bool            `json:"success"`
	StatusCode     int             `json:"status_code"`
	InputTokens    int             `json:"input_tokens"`
	OutputTokens   int             `json:"output_tokens"`
	ThinkingTokens *int            `json:"thinking_tokens"`
	DurationMs     int64           `json:"duration_ms"`
	FirstTokenMs   int64           `json:"first_token_ms"`
	TPS            float64         `json:"tps"`
	Effort         string          `json:"effort"`
	Error          string          `json:"error"`
	Request        json.RawMessage `json:"request" gorm:"type:text;serializer:json"`
	Response       string          `json:"response" gorm:"type:text"`
}

func GetAPILog(id int64) (APILog, bool) {
	var out APILog
	if db.First(&out, id).Error != nil {
		return APILog{}, false
	}
	return out, true
}

// InsertAPILog 写入调用日志。
func InsertAPILog(l APILog) {
	if db == nil {
		return
	}
	if l.CreatedAt == "" {
		l.CreatedAt = nowUTC()
	}
	_ = db.Create(&l).Error
}

// logFilterQuery 按过滤条件约束查询；两个维度都给出时取交集。
func logFilterQuery(q *gorm.DB, filter APILogFilter) *gorm.DB {
	if filter.Account != "" {
		q = q.Where("account LIKE ?", "%"+filter.Account+"%")
	}
	if filter.APIKey != "" {
		q = q.Where("api_key_name LIKE ?", "%"+filter.APIKey+"%")
	}
	return q
}

// ListAPILogs 返回调用日志，不带请求体与响应体。
func ListAPILogs(limit, offset int, filter APILogFilter) []APILog {
	if limit <= 0 {
		limit = 50
	}
	if offset < 0 {
		offset = 0
	}
	q := logFilterQuery(db.Omit("Request", "Response"), filter)
	var out []APILog
	if err := q.Order("id DESC").Limit(limit).Offset(offset).Find(&out).Error; err != nil {
		return []APILog{}
	}
	return out
}

// CountAPILogs 返回日志数。
func CountAPILogs(filter APILogFilter) int {
	var n int64
	if err := logFilterQuery(db.Model(&APILog{}), filter).Count(&n).Error; err != nil {
		return 0
	}
	return int(n)
}

func DeleteAPILogs(ids []int64) int64 {
	return db.Delete(&APILog{}, ids).RowsAffected
}

func TrimAPILogs(keep int) int64 {
	if keep == 0 {
		return db.Where("id > 0").Delete(&APILog{}).RowsAffected
	}
	var cutoff APILog
	if db.Select("id").Order("id DESC").Offset(keep).Take(&cutoff).Error != nil {
		return 0
	}
	return db.Where("id <= ?", cutoff.ID).Delete(&APILog{}).RowsAffected
}
