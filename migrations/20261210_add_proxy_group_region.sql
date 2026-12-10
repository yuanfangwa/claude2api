-- 出口分组的实测地区与受限状态（代码侧 AutoMigrate 亦会自动补列，二选一）。
-- region：最近一次实测的出口国家码；blocked_reason：非空表示组内账号不参与调度、刷新与均分。
ALTER TABLE proxy_groups ADD COLUMN region TEXT NOT NULL DEFAULT '';
ALTER TABLE proxy_groups ADD COLUMN blocked_reason TEXT NOT NULL DEFAULT '';
