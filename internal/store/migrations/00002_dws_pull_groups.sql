ALTER TABLE im_accounts RENAME COLUMN conversation_ids TO dws_group_ids;
UPDATE im_accounts SET dws_group_ids = '{}' WHERE platform <> 'dingtalk' OR NOT pull_context;
ALTER TABLE im_accounts DROP COLUMN shared_groups_verified;
COMMENT ON COLUMN im_accounts.dws_group_ids IS '定时拉取群上下文的钉钉会话 ID';
