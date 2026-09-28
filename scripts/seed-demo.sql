-- scanfix 本地演示数据（仅供本地开发预览，勿用于生产）。
-- 用法：./scripts/seed-demo.sh [db路径]（默认 ./data/app.db）。固定 UUID + INSERT OR IGNORE，可重复执行。
PRAGMA busy_timeout=5000;

-- ===== 库 =====
INSERT OR IGNORE INTO libraries(id,name,private_repo_url,upstream_repo_url,project_type,dev_owner,test_owner,created_by,created_at,updated_at) VALUES
('a0000000-0000-4000-8000-000000000001','react-native-modal','https://gitcode.com/example-scan/rntpc_react-native-modal','https://gitcode.com/EXAMPLE-RN/rntpc_react-native-modal','rn','dev1','test1','admin',strftime('%s','now')-86400*7,strftime('%s','now')-86400*7),
('a0000000-0000-4000-8000-000000000002','rntpc_datetimepicker','https://gitcode.com/EXAMPLE-RN/rntpc_datetimepicker','https://gitcode.com/EXAMPLE-RN/rntpc_datetimepicker','rn','dev1','test1','admin',strftime('%s','now')-86400*6,strftime('%s','now')-86400*6);

-- ===== 批次 =====
INSERT OR IGNORE INTO scan_batches(id,library_id,branch_name,framework_version,batch_date,base_branch,head_sha,baseline_sha,last_commit_at,last_synced_at,sync_status,created_by,created_at,updated_at) VALUES
('b0000000-0000-4000-8000-000000000001','a0000000-0000-4000-8000-000000000001','br_rnoh0.72_0824','0.72','0824','br_rnoh0.72','d5f6f59000000000000000000000000000aa01','4474aa3000000000000000000000000000bb01',strftime('%s','now')-86400*2,strftime('%s','now')-3600,'ok','admin',strftime('%s','now')-86400*7,strftime('%s','now')-3600),
('b0000000-0000-4000-8000-000000000002','a0000000-0000-4000-8000-000000000001','br_rnoh0.77_0901','0.77','0901','br_rnoh0.77','e7a8b90000000000000000000000000000aa02','5567bc4000000000000000000000000000bb02',strftime('%s','now')-86400,strftime('%s','now')-7200,'ok','admin',strftime('%s','now')-86400*3,strftime('%s','now')-7200),
('b0000000-0000-4000-8000-000000000003','a0000000-0000-4000-8000-000000000002','br_0.72_0824','0.72','0824','br_rnoh0.72','f8b9ca0000000000000000000000000000aa03','6678cd5000000000000000000000000000bb03',NULL,strftime('%s','now')-86400,'ok','admin',strftime('%s','now')-86400*6,strftime('%s','now')-86400);

-- ===== 白盒问题（批次 0.72_0824，覆盖各种确认状态） =====
INSERT OR IGNORE INTO whitebox_findings(id,batch_id,finding_key,title,problem_type,checklist_category,file,line,symbol,description,raw,needs_review,
  dev_verdict,dev_problem_type,dev_severity,dev_note,dev_confirmed_by,dev_confirmed_at,
  test_verdict,test_note,test_confirmed_by,test_confirmed_at,created_at,updated_at) VALUES
('c0000000-0000-4000-8000-000000000001','b0000000-0000-4000-8000-000000000001','C03-M01-P01-001','边缘手势回调中除零导致崩溃','crash','空指针/除零','src/ModalGestureHandler.cpp',182,'onEdgePan','手势速度为 0 时未做判空，直接作为除数。','{"defect_kind":"除零崩溃"}',0,
 '是问题','崩溃','L0','确认为除零，需加保护','dev1',strftime('%s','now')-86400*4,
 '是问题','真机复现崩溃','test1',strftime('%s','now')-86400*3,strftime('%s','now')-86400*6,strftime('%s','now')-86400*3),
('c0000000-0000-4000-8000-000000000002','b0000000-0000-4000-8000-000000000001','C03-M01-P01-002','backdrop 透明度动画闪烁','malfunction','动画时序','src/Backdrop.tsx',64,'Backdrop','透明度插值在快速开关时跳变。','{"defect_kind":"动画异常"}',0,
 '是问题','功能异常','L2','出现概率低，降级 L2','dev1',strftime('%s','now')-86400*4,
 '待确认',NULL,NULL,NULL,strftime('%s','now')-86400*6,strftime('%s','now')-86400*4),
('c0000000-0000-4000-8000-000000000003','b0000000-0000-4000-8000-000000000001','C03-M01-P01-003','prop 默认值与文档不符','malfunction','API 一致性','src/types.ts',12,'ModalProps','文档默认值 false，实际为 true。','{"defect_kind":"文档不一致"}',0,
 '非问题',NULL,NULL,'0.72 分支文档未更新，以代码为准','dev1',strftime('%s','now')-86400*4,
 '非问题','同意开发结论','test1',strftime('%s','now')-86400*3,strftime('%s','now')-86400*6,strftime('%s','now')-86400*3),
('c0000000-0000-4000-8000-000000000004','b0000000-0000-4000-8000-000000000001','C03-M01-P01-004','横屏下遮罩点击区域偏移','malfunction','布局适配','src/Modal.tsx',233,'MeasureLayout','横屏状态栏高度未纳入偏移计算。','{"defect_kind":"布局错误"}',0,
 '待确认',NULL,NULL,NULL,NULL,NULL,
 '待确认',NULL,NULL,NULL,strftime('%s','now')-86400*6,strftime('%s','now')-86400*6),
('c0000000-0000-4000-8000-000000000005','b0000000-0000-4000-8000-000000000001','C03-M01-P01-005','连续弹出时内存泄漏','crash','资源释放','src/ModalManager.cpp',97,'~ModalManager','关闭时未释放 gesture handler。','{"defect_kind":"内存泄漏"}',1,
 '待确认',NULL,NULL,NULL,NULL,NULL,
 '是问题','压测内存持续上涨','test1',strftime('%s','now')-86400*2,strftime('%s','now')-86400*6,strftime('%s','now')-86400*2),
-- 批次 0.77_0901：同一问题跨版本再现（独立行，确认状态重新走）
('c0000000-0000-4000-8000-000000000006','b0000000-0000-4000-8000-000000000002','C03-M01-P01-001','边缘手势回调中除零导致崩溃','crash','空指针/除零','src/ModalGestureHandler.cpp',195,'onEdgePan','手势速度为 0 时未做判空，直接作为除数。','{"defect_kind":"除零崩溃"}',0,
 '待确认',NULL,NULL,NULL,NULL,NULL,
 '待确认',NULL,NULL,NULL,strftime('%s','now')-86400,strftime('%s','now')-86400);

-- ===== 白盒 Bug Demo =====
INSERT OR IGNORE INTO whitebox_demos(id,batch_id,case_key,finding_id,title,compile_status,hap_path,raw,
  dev_result,dev_note,dev_by,dev_at,test_result,test_note,test_by,test_at,created_at,updated_at) VALUES
('d0000000-0000-4000-8000-000000000001','b0000000-0000-4000-8000-000000000001','BUG-DEMO-crash-C03-M01-P01-01','c0000000-0000-4000-8000-000000000001','复现：边缘手势除零崩溃','success','bug_demo/dist/entry-default-unsigned.hap','{"level":"L0"}',
 '不通过','按步骤必现崩溃','dev1',strftime('%s','now')-86400*3,'不通过','复现一致','test1',strftime('%s','now')-86400*2,strftime('%s','now')-86400*5,strftime('%s','now')-86400*2),
('d0000000-0000-4000-8000-000000000002','b0000000-0000-4000-8000-000000000001','BUG-DEMO-malfunction-C03-M01-P01-02','c0000000-0000-4000-8000-000000000002','复现：backdrop 闪烁','success','bug_demo/dist/entry-default-unsigned.hap','{"level":"L2"}',
 '通过','未观察到闪烁','dev1',strftime('%s','now')-86400*3,'待测试',NULL,NULL,NULL,strftime('%s','now')-86400*5,strftime('%s','now')-86400*3);

-- ===== 黑盒用例 =====
INSERT OR IGNORE INTO blackbox_cases(id,batch_id,case_key,module_code,module_name,title,level,test_steps,expected_result,demo_compile_status,raw,
  dev_result,dev_note,dev_by,dev_at,test_result,test_note,test_by,test_at,created_at,updated_at) VALUES
('e0000000-0000-4000-8000-000000000001','b0000000-0000-4000-8000-000000000001','F-01-01','F-01','基础弹窗','打开/关闭模态框基础流程','L0','[{"action":"点击打开按钮","checkpoint":"模态框可见"},{"action":"点击遮罩","checkpoint":"模态框关闭"}]','模态框正常打开并可通过遮罩关闭','success','{}',
 '通过',NULL,'dev1',strftime('%s','now')-86400*3,'通过',NULL,'test1',strftime('%s','now')-86400*2,strftime('%s','now')-86400*6,strftime('%s','now')-86400*2),
('e0000000-0000-4000-8000-000000000002','b0000000-0000-4000-8000-000000000001','F-01-02','F-01','基础弹窗','边缘手势快速滑动','L1','[{"action":"从屏幕左缘快速右滑","checkpoint":"页面不崩溃"}]','手势被正确消费，无崩溃','success','{}',
 '不通过','必现崩溃，关联 C03-M01-P01-001','dev1',strftime('%s','now')-86400*3,'不通过','同上','test1',strftime('%s','now')-86400*2,strftime('%s','now')-86400*6,strftime('%s','now')-86400*2),
('e0000000-0000-4000-8000-000000000003','b0000000-0000-4000-8000-000000000001','F-02-01','F-02','动画','backdrop 透明度动画','L1','[{"action":"快速重复开关模态框","checkpoint":"透明度过渡平滑"}]','无闪烁跳变','failed','{}',
 '待测试',NULL,NULL,NULL,'待测试',NULL,NULL,NULL,strftime('%s','now')-86400*6,strftime('%s','now')-86400*6);

-- ===== 用例↔问题关联（case_issue_links，迁移 0023 起；related=关联既有 / source=转出） =====
-- 关联既有问题：黑盒 F-01-02 → C03-M01-P01-001
INSERT OR IGNORE INTO case_issue_links(id,case_type,case_id,finding_id,role,created_by,created_at) VALUES
('96000000-0000-4000-8000-000000000001','blackbox','e0000000-0000-4000-8000-000000000002','c0000000-0000-4000-8000-000000000001','related','dev1',strftime('%s','now')-86400*2);
-- 转出新问题：demo 复现失败根因是另一个问题（M6 兜底场景）→ P-001 + role=source link
INSERT OR IGNORE INTO whitebox_findings(id,batch_id,finding_key,title,problem_type,description,
  dev_verdict,dev_problem_type,dev_severity,dev_confirmed_by,dev_confirmed_at,created_at,updated_at) VALUES
('c0000000-0000-4000-8000-000000000010','b0000000-0000-4000-8000-000000000001','P-001','Demo 复现失败转出的新问题','case_found','用例 BUG-DEMO-crash-C03-M01-P01-01 测试不通过转出的问题。',
 '是问题','崩溃','L1','dev1',strftime('%s','now')-86400*2,strftime('%s','now')-86400*2,strftime('%s','now')-86400*2);
INSERT OR IGNORE INTO case_issue_links(id,case_type,case_id,finding_id,role,created_by,created_at) VALUES
('96000000-0000-4000-8000-000000000002','demo','d0000000-0000-4000-8000-000000000001','c0000000-0000-4000-8000-000000000010','source','dev1',strftime('%s','now')-86400*2);

-- ===== 灰盒用例 =====
INSERT OR IGNORE INTO graybox_cases(id,batch_id,case_key,class_code,title,raw,
  dev_result,dev_note,dev_by,dev_at,test_result,test_note,test_by,test_at,created_at,updated_at) VALUES
('e1000000-0000-4000-8000-000000000001','b0000000-0000-4000-8000-000000000001','GB-C01-001','C01','异常场景：手势速度为 0 时触发回调','{"apis":["onEdgePan"],"assertion":"不崩溃"}',
 '通过',NULL,'dev1',strftime('%s','now')-86400*3,'待测试',NULL,NULL,NULL,strftime('%s','now')-86400*6,strftime('%s','now')-86400*3),
('e1000000-0000-4000-8000-000000000002','b0000000-0000-4000-8000-000000000001','GB-C01-002','C01','异常场景：连续 50 次弹出/关闭','{"apis":["show","hide"],"assertion":"内存无持续增长"}',
 '待测试',NULL,NULL,NULL,'待测试',NULL,NULL,NULL,strftime('%s','now')-86400*6,strftime('%s','now')-86400*6);

-- ===== 修复组 + commit + 关联 =====
INSERT OR IGNORE INTO fix_groups(id,library_id,title,status,dev_confirmed_by,dev_confirmed_at,ai_precheck_status,created_at,updated_at) VALUES
('90000000-0000-4000-8000-000000000001','a0000000-0000-4000-8000-000000000001','fix: 修复边缘手势除零问题','修复完成','dev1',strftime('%s','now')-86400*2,'done',strftime('%s','now')-86400*3,strftime('%s','now')-86400*2),
('90000000-0000-4000-8000-000000000002','a0000000-0000-4000-8000-000000000001','fix: backdrop 动画插值保护','待确认',NULL,NULL,'pending',strftime('%s','now')-3600*5,strftime('%s','now')-3600*5);

INSERT OR IGNORE INTO fix_commits(id,fix_group_id,batch_id,sha,author_name,author_email,message,committed_at,files_changed,diff_stat,created_at,updated_at) VALUES
('91000000-0000-4000-8000-000000000001','90000000-0000-4000-8000-000000000001','b0000000-0000-4000-8000-000000000001','d5f6f59000000000000000000000000000aa01','dev1','dev1@example.com','fix: 修复边缘手势除零问题',strftime('%s','now')-86400*3,'["src/ModalGestureHandler.cpp"]','1 files changed, +4 -0',strftime('%s','now')-86400*3,strftime('%s','now')-86400*3),
('91000000-0000-4000-8000-000000000002','90000000-0000-4000-8000-000000000002','b0000000-0000-4000-8000-000000000002','e7a8b90000000000000000000000000000aa02','dev1','dev1@example.com','fix: backdrop 动画插值保护',strftime('%s','now')-3600*5,'["src/Backdrop.tsx"]','1 files changed, +6 -2',strftime('%s','now')-3600*5,strftime('%s','now')-3600*5);

INSERT OR IGNORE INTO fix_links(id,owner_type,owner_id,target_type,target_id,source,confidence,created_at) VALUES
('92000000-0000-4000-8000-000000000001','group','90000000-0000-4000-8000-000000000001','whitebox_finding','c0000000-0000-4000-8000-000000000001','ai',0.92,strftime('%s','now')-86400*3),
('92000000-0000-4000-8000-000000000002','group','90000000-0000-4000-8000-000000000001','blackbox_case','e0000000-0000-4000-8000-000000000002','dev',NULL,strftime('%s','now')-86400*2);

-- ===== 验证测试集 =====
INSERT OR IGNORE INTO test_suites(id,batch_id,path,commit_sha,parsed_at,created_at,updated_at) VALUES
('93000000-0000-4000-8000-000000000001','b0000000-0000-4000-8000-000000000001','fix_verify/test-cases.json','d5f6f59000000000000000000000000000aa01',strftime('%s','now')-86400*2,strftime('%s','now')-86400*2,strftime('%s','now')-86400*2);

INSERT OR IGNORE INTO test_suite_cases(id,suite_id,case_key,title,related,raw,
  dev_result,dev_by,dev_at,test_result,test_note,test_by,test_at,created_at,updated_at) VALUES
('94000000-0000-4000-8000-000000000001','93000000-0000-4000-8000-000000000001','FX-001','边缘手势除零修复验证','["C03-M01-P01-001","F-01-02"]','{"steps":[{"action":"左缘快速右滑","checkpoint":"不崩溃"}]}',
 '通过','dev1',strftime('%s','now')-86400*2,'通过',NULL,'test1',strftime('%s','now')-86400,strftime('%s','now')-86400*2,strftime('%s','now')-86400),
('94000000-0000-4000-8000-000000000002','93000000-0000-4000-8000-000000000001','FX-002','内存泄漏回归验证','["C03-M01-P01-005","GB-C01-002"]','{"steps":[{"action":"连续弹出关闭 50 次","checkpoint":"内存平稳"}]}',
 NULL,NULL,NULL,'待测试',NULL,NULL,NULL,strftime('%s','now')-86400*2,strftime('%s','now')-86400*2);

-- ===== 原库 PR =====
INSERT OR IGNORE INTO upstream_prs(id,library_id,fix_group_id,pr_url,pr_title,target_branch,status,submitted_by,submitted_at,updated_by,created_at,updated_at) VALUES
('95000000-0000-4000-8000-000000000001','a0000000-0000-4000-8000-000000000001','90000000-0000-4000-8000-000000000001','https://gitcode.com/EXAMPLE-RN/rntpc_react-native-modal/pulls/42','fix: 边缘手势除零保护','br_rnoh0.72','评审中','dev1',strftime('%s','now')-86400,'dev1',strftime('%s','now')-86400,strftime('%s','now')-86400);
