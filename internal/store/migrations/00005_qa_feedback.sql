ALTER TABLE qa_records
  ADD COLUMN IF NOT EXISTS conversation_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS sender_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS question_message_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS answer_message_id TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS conversation_input TEXT NOT NULL DEFAULT '',
  ADD COLUMN IF NOT EXISTS delivered BOOLEAN NOT NULL DEFAULT FALSE;

CREATE INDEX IF NOT EXISTS idx_qa_feedback_scope
  ON qa_records (project_id, conversation_id, sender_id, created_at DESC)
  WHERE delivered AND status = 'answered';
