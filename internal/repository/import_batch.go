package repository

import (
	"errors"

	"gorm.io/gorm"
)

// ImportBatch 是一次批量导入的批次汇总。批次记录是留痕不是关键路径：
// 写失败由调用方 slog 报警，导入结果照常返回。
// 记录不含原始 sessionKey——失败的死 key 落库等于留一堆陈旧凭证。
type ImportBatch struct {
	ID int64 `json:"id" gorm:"primaryKey"`
	// CreatedAt 是批次完成时刻（UTC 字符串，服务端生成）。
	CreatedAt    string `json:"created_at" gorm:"not null;default:''"`
	Total        int    `json:"total" gorm:"not null;default:0"`
	Imported     int    `json:"imported" gorm:"not null;default:0"`
	Failed       int    `json:"failed" gorm:"not null;default:0"`
	ProxyGroupID int64  `json:"proxy_group_id" gorm:"not null;default:0"`
}

// TableName 指定表名。
func (ImportBatch) TableName() string {
	return "import_batches"
}

// ImportBatchItem 是批次内一条导入结果。Email 为空表示该 sessionKey 查询失败、
// 邮箱未知——恰恰是"哪些 key 死了"的主要留痕。
// SessionKey 只在失败条目上有值（按 2026-12-17 修订设计，供按批次导出重试；
// 成功条目的 key 已在账号表里，不重复落库）。
type ImportBatchItem struct {
	ID         int64  `json:"id" gorm:"primaryKey"`
	BatchID    int64  `json:"batch_id" gorm:"not null;default:0;index"`
	ItemIndex  int    `json:"item_index" gorm:"not null;default:0"`
	Email      string `json:"email" gorm:"not null;default:''"`
	OK         bool   `json:"ok" gorm:"not null"`
	Reason     string `json:"reason" gorm:"not null;default:''"`
	SessionKey string `json:"session_key" gorm:"not null;default:''"`
}

// TableName 指定表名。
func (ImportBatchItem) TableName() string {
	return "import_batch_items"
}

// ImportBatchWithItems 是查询视图：批次带按 item_index 升序的明细。
type ImportBatchWithItems struct {
	ImportBatch
	Items []ImportBatchItem `json:"items"`
}

// InsertImportBatch 写入批次与明细（单事务），并把历史裁剪到最近 keep 批（明细一并删，
// keep<=0 不裁剪）；返回批次 ID。CreatedAt 由服务端统一生成，忽略调用方传入值。
func InsertImportBatch(b *ImportBatch, items []ImportBatchItem, keep int) (int64, error) {
	if b == nil {
		return 0, errors.New("批次为空")
	}
	b.CreatedAt = nowUTC()
	err := db.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(b).Error; err != nil {
			return err
		}
		for i := range items {
			items[i].BatchID = b.ID
		}
		if len(items) > 0 {
			if err := tx.Create(&items).Error; err != nil {
				return err
			}
		}
		if keep > 0 {
			var cutoff ImportBatch
			// 第 keep 新批（最后保留的一批）的 ID 即裁剪线：更旧的批次与明细一起删。
			if err := tx.Where("id <= ?", b.ID).Order("id DESC").Offset(keep - 1).Limit(1).Find(&cutoff).Error; err == nil && cutoff.ID > 0 {
				tx.Where("id < ?", cutoff.ID).Delete(&ImportBatch{})
				tx.Where("batch_id < ?", cutoff.ID).Delete(&ImportBatchItem{})
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return b.ID, nil
}

// ListImportBatches 返回最近 limit 批（新在前，limit<=0 用默认 20），每批带按
// item_index 升序的明细。
func ListImportBatches(limit int) []ImportBatchWithItems {
	if limit <= 0 {
		limit = 20
	}
	var batches []ImportBatch
	if err := db.Order("id DESC").Limit(limit).Find(&batches).Error; err != nil {
		return []ImportBatchWithItems{}
	}
	out := make([]ImportBatchWithItems, 0, len(batches))
	for _, b := range batches {
		items := []ImportBatchItem{}
		db.Where("batch_id = ?", b.ID).Order("item_index ASC").Find(&items)
		out = append(out, ImportBatchWithItems{ImportBatch: b, Items: items})
	}
	return out
}
