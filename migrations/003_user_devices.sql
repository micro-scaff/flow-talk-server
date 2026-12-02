-- 迁移已有的单设备记录。新服务部署前暂停旧实例以免旧写入覆盖回填。
SET @ddl = IF(
  EXISTS(SELECT 1 FROM information_schema.columns WHERE table_schema=DATABASE()
         AND table_name='user_devices' AND column_name='device_id'),
  'SELECT 1',
  'ALTER TABLE user_devices ADD COLUMN device_id VARCHAR(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NULL'
);
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

UPDATE user_devices
SET device_id = CASE
  WHEN JSON_TYPE(JSON_EXTRACT(data, '$.device_id')) = 'STRING'
   AND CHAR_LENGTH(TRIM(JSON_UNQUOTE(JSON_EXTRACT(data, '$.device_id')))) BETWEEN 1 AND 128
  THEN TRIM(JSON_UNQUOTE(JSON_EXTRACT(data, '$.device_id')))
  ELSE 'legacy'
END
WHERE device_id IS NULL;

SET @ddl = IF(
  EXISTS(SELECT 1 FROM information_schema.statistics WHERE table_schema=DATABASE()
         AND table_name='user_devices' AND index_name='uk_user_devices_user'),
  'ALTER TABLE user_devices DROP INDEX uk_user_devices_user, ADD UNIQUE KEY uk_user_devices_device (user_id, device_id)',
  'SELECT 1'
);
PREPARE stmt FROM @ddl;
EXECUTE stmt;
DEALLOCATE PREPARE stmt;

ALTER TABLE user_devices MODIFY device_id VARCHAR(128) CHARACTER SET utf8mb4 COLLATE utf8mb4_bin NOT NULL DEFAULT 'legacy';
