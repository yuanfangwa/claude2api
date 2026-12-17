package repository

import "testing"

func TestInsertAndListImportBatch(t *testing.T) {
	setupTestDB(t)

	batch := &ImportBatch{Total: 3, Imported: 2, Failed: 1, ProxyGroupID: 7}
	items := []ImportBatchItem{
		{ItemIndex: 2, Email: "c@x", OK: true},
		{ItemIndex: 0, Email: "", OK: false, Reason: "查询账号信息失败", SessionKey: "fake-key-甲"},
		{ItemIndex: 1, Email: "b@x", OK: true},
	}
	id, err := InsertImportBatch(batch, items, 100)
	if err != nil {
		t.Fatal(err)
	}
	if id == 0 || batch.ID != id || batch.CreatedAt == "" {
		t.Fatalf("插入后应回填 ID 与时间: %+v err=%v", batch, err)
	}

	batches := ListImportBatches(20)
	if len(batches) != 1 {
		t.Fatalf("应查到 1 批: %d", len(batches))
	}
	got := batches[0]
	if got.ID != id || got.Total != 3 || got.Imported != 2 || got.Failed != 1 || got.ProxyGroupID != 7 || got.CreatedAt == "" {
		t.Fatalf("批次字段不一致: %+v", got.ImportBatch)
	}
	if len(got.Items) != 3 {
		t.Fatalf("明细应 3 条: %d", len(got.Items))
	}
	// 明细按 item_index 升序返回，与写入顺序无关。
	for i, item := range got.Items {
		if item.ItemIndex != i {
			t.Fatalf("明细应按 item_index 升序: %+v", got.Items)
		}
		item.BatchID = id
	}
	if got.Items[0].OK || got.Items[0].Email != "" || got.Items[0].Reason != "查询账号信息失败" {
		t.Fatalf("失败明细应无邮箱带原因: %+v", got.Items[0])
	}
	// 失败条目按修订设计存 sessionKey（供按批次导出）；成功条目不重复落库。
	if got.Items[0].SessionKey != "fake-key-甲" {
		t.Fatalf("失败明细应带 sessionKey 供导出: %+v", got.Items[0])
	}
	if got.Items[1].SessionKey != "" || got.Items[2].SessionKey != "" {
		t.Fatalf("成功明细不应存 sessionKey: %+v %+v", got.Items[1], got.Items[2])
	}
	if !got.Items[1].OK || got.Items[1].Email != "b@x" || got.Items[2].Email != "c@x" {
		t.Fatalf("成功明细应带邮箱: %+v %+v", got.Items[1], got.Items[2])
	}
}

func TestImportBatchPrune(t *testing.T) {
	setupTestDB(t)

	var firstID int64
	for i := 0; i < 101; i++ {
		b := &ImportBatch{Total: 1, Imported: 0, Failed: 1}
		items := []ImportBatchItem{{ItemIndex: 0, OK: false, Reason: "查询账号信息失败"}}
		id, err := InsertImportBatch(b, items, 100)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstID = id
		}
	}

	batches := ListImportBatches(200)
	if len(batches) != 100 {
		t.Fatalf("应只保留最近 100 批: %d", len(batches))
	}
	for _, b := range batches {
		if b.ID == firstID {
			t.Fatal("最旧一批应被裁剪")
		}
		if len(b.Items) != 1 {
			t.Fatalf("旧批次的明细应一并裁剪: %+v", b)
		}
	}
	// 直接数表：明细必须与批次一起裁到恰好 100 条，且不允许出现孤儿明细。
	var items, orphans int64
	db.Model(&ImportBatchItem{}).Count(&items)
	db.Model(&ImportBatchItem{}).Where("batch_id NOT IN (SELECT id FROM import_batches)").Count(&orphans)
	if items != 100 || orphans != 0 {
		t.Fatalf("裁剪后明细应恰 100 条且无孤儿: items=%d orphans=%d", items, orphans)
	}
}

func TestListImportBatchesEmpty(t *testing.T) {
	setupTestDB(t)

	got := ListImportBatches(20)
	if got == nil || len(got) != 0 {
		t.Fatalf("空库应返回空切片非 nil: %+v", got)
	}
	if got := ListImportBatches(0); got == nil {
		t.Fatal("limit<=0 应回退默认值不报错")
	}
}
