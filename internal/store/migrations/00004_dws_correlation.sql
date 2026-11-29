ALTER TABLE im_inbox ADD COLUMN IF NOT EXISTS dws_review_key TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS im_inbox_dws_window ON im_inbox (session_key, next_at DESC, id DESC)
  WHERE state IN ('context','done') AND payload->>'Source'='pull';

CREATE INDEX IF NOT EXISTS qa_records_dws_window ON qa_records (project_id, source_account_id, conversation_id, created_at DESC)
  WHERE source_channel='dingtalk' AND conversation_type='group';
