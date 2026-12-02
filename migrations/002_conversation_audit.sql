-- 操作与业务写入同事务提交。独立保留操作人和目标 ID，供运维审计。
CREATE TABLE IF NOT EXISTS conversation_audit (
  id BIGINT NOT NULL PRIMARY KEY AUTO_INCREMENT,
  conversation_id BIGINT NOT NULL,
  actor_id BIGINT NOT NULL,
  target_id BIGINT NOT NULL,
  action VARCHAR(32) NOT NULL,
  created_at DATETIME(6) NOT NULL,
  KEY idx_conversation_audit_conversation_id (conversation_id, id)
) ENGINE=InnoDB;
