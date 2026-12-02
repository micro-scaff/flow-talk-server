-- message_id 为 NULL 表示尚未与聊天消息绑定。旧消息 URL 由兼容路由按会话权限读取。
CREATE TABLE IF NOT EXISTS media_resources (
  id VARCHAR(80) CHARACTER SET ascii COLLATE ascii_bin NOT NULL PRIMARY KEY,
  owner_id BIGINT NOT NULL,
  conversation_id BIGINT NULL,
  message_id BIGINT NULL,
  purpose ENUM('avatar','attachment') NOT NULL,
  resource_type ENUM('image','video') NOT NULL,
  size_bytes BIGINT NOT NULL,
  created_at DATETIME(6) NOT NULL,
  KEY idx_media_resources_pending (purpose, message_id, created_at),
  KEY idx_media_resources_owner (owner_id, created_at)
) ENGINE=InnoDB;
