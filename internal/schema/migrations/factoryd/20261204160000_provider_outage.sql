-- A step the model provider keeps refusing waits with no due: waiting_since
-- is when its wait began. A project's outage files one card, which asks
-- through a case of its own kind.
ALTER TABLE case_steps ADD COLUMN IF NOT EXISTS waiting_since timestamptz;
ALTER TABLE cases DROP CONSTRAINT cases_kind_check;
ALTER TABLE cases ADD CONSTRAINT cases_kind_check CHECK (kind IN ('session_cap','agent_time_cap','budget_floor','day_cap','month_cap','factory_month_cap','project_cap','checkin_human','checkin_share','checkin_failed','gate_stop','findings_repeated','dependency_closed','wait_expired','pod_never_started','provider_refused','no_answer','content_filter','image_wait','screening_suspect','agent_escalate','agent_request_info','plan_question','plan_confirmation','merge_approval','human_card','other','dependency_failed','monitor_flag','judgment_budget','policy_class','red_main','roll_held','config_refused','plan_criteria','plan_held','provider_freeze','platform_fault','platform_deaths','provider_outage'));
