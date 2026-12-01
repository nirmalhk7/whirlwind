-- Closed, synthetic state. Historical payloads deliberately omit newer optional fields.
INSERT INTO resources VALUES
    ('execution_plans','fixture-plan',4,
     '{"id":"fixture-plan","project_id":"fixture-project","plan_version":2,"stage":"paused","resume_stage":"implementation","last_attempt_id":"fixture-attempt","budget":{"max_attempts":5,"max_runtime_seconds":900,"max_tokens":700,"attempt_tokens":140},"wait":{"kind":"human_decision","reason":"Synthetic decision pending","resume_stage":"implementation","plan_version":2,"policy_hash":"fixture-policy"},"plan":{"scope":["docs/fixture.md"],"approval":{"document_hash":"fixture-document","plan_version":2,"configuration_hash":"fixture-configuration","references":[]}}}',
     '2025-01-01T00:00:00Z'),
    ('plan_versions','fixture-plan:2',1,
     '{"scope":["docs/fixture.md"],"approval":{"document_hash":"fixture-document","plan_version":2,"configuration_hash":"fixture-configuration","references":[]}}',
     '2025-01-01T00:00:00Z'),
    ('sessions','fixture-attempt',3,
     '{"attempt_id":"fixture-attempt","plan_id":"fixture-plan","project_id":"fixture-project","plan_version":2,"status":"interrupted","finished":true}',
     '2025-01-01T00:00:00Z'),
    ('usage','fixture-attempt',1,
     '{"attempt_id":"fixture-attempt","plan_id":"fixture-plan","project_id":"fixture-project","attempt_usage":{"total_tokens":120},"elapsed_ms":2500}',
     '2025-01-01T00:00:00Z'),
    ('budget_reservations','fixture-reservation',1,
     '{"attempt_id":"fixture-reservation","plan_id":"fixture-plan","status":"uncertain","tokens":140,"runtime_seconds":60}',
     '2025-01-01T00:00:00Z');

INSERT INTO plan_versions(version_id, plan_id, plan_version, specification, document_hash,
                          configuration_hash, requirements, configuration_references, data, created_at)
SELECT id,'fixture-plan',2,'Synthetic plan','fixture-document','fixture-configuration','[]','[]',data,updated_at
FROM resources WHERE kind='plan_versions' AND id='fixture-plan:2';

INSERT INTO artifacts(id, attempt_id, kind, content_type, bytes, stored_bytes, sha256, truncated, created_at, content)
VALUES ('fixture-artifact','fixture-attempt','message','text/plain',16,16,
        '1f49789e450b42af7ccf193988a0205588ccef66bc28a165332c2e782b9b4959',0,'2025-01-01T00:00:00Z',CAST('fixture evidence' AS BLOB));
INSERT INTO attempt_events(sequence,attempt_id,kind,artifact_id,created_at)
VALUES (3,'fixture-attempt','message','fixture-artifact','2025-01-01T00:00:00Z');

INSERT INTO events(id,kind,resource_id,data,created_at)
SELECT 7,kind,id,data,updated_at FROM resources WHERE kind='execution_plans';
INSERT INTO idempotency VALUES ('fixture-key','fixture-request',202,CAST('{"id":"fixture-plan"}' AS BLOB));
