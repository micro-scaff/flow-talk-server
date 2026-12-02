-- MySQL 8.0。先备份并停止旧实例后执行，DDL 会隐式提交。
-- 每条结构变更独立检查，允许在中途失败修正原因后重跑。
SET @ddl = IF(
    EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema = DATABASE()
           AND table_name = 'conversations' AND column_name = 'state_revision'),
    'SELECT 1',
    'ALTER TABLE conversations ADD COLUMN state_revision BIGINT NOT NULL DEFAULT 0'
);
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = IF(
    EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema = DATABASE()
           AND table_name = 'conversations' AND column_name = 'creation_key'),
    'SELECT 1',
    'ALTER TABLE conversations ADD COLUMN creation_key CHAR(64) CHARACTER SET ascii COLLATE ascii_bin NULL'
);
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

SET @ddl = IF(
    EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema = DATABASE()
           AND table_name = 'conversations' AND index_name = 'uk_conversations_creation_key'),
    'SELECT 1',
    'ALTER TABLE conversations ADD UNIQUE KEY uk_conversations_creation_key (creation_key)'
);
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

-- 给旧数据补齐版本。保留更大的现有版本，重复执行不会降低版本。
UPDATE conversations c
LEFT JOIN (
    SELECT conversation_id, MAX(last_read_message_id) AS highest_read
    FROM conversation_members GROUP BY conversation_id
) cm ON cm.conversation_id = c.id
SET c.state_revision = GREATEST(c.state_revision,
    COALESCE(c.last_message_id, 0) + COALESCE(cm.highest_read, 0) + 1);

-- 修复旧的并发撤回可能留下的不一致摘要，包括整个会话已无正常消息的情况。
UPDATE conversations c
LEFT JOIN (
    SELECT conversation_id, MAX(id) AS message_id FROM messages
    WHERE status = 'normal' GROUP BY conversation_id
) latest ON latest.conversation_id = c.id
LEFT JOIN messages m ON m.id = latest.message_id
SET c.last_message_id = m.id, c.last_message_at = m.sent_at,
    c.state_revision = c.state_revision + 1
WHERE NOT (c.last_message_id <=> m.id) OR NOT (c.last_message_at <=> m.sent_at);
