-- 出口分组：账号归属分组，出站经分组代理（代码侧 AutoMigrate 亦会自动建表补列，二选一）。
CREATE TABLE IF NOT EXISTS proxy_groups (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL,
  proxy_url TEXT NOT NULL DEFAULT '',
  enabled BOOLEAN NOT NULL DEFAULT 1,
  note TEXT NOT NULL DEFAULT '',
  created_at TEXT NOT NULL DEFAULT ''
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_proxy_groups_name ON proxy_groups (name);
ALTER TABLE accounts ADD COLUMN proxy_group_id INTEGER NOT NULL DEFAULT 0;
