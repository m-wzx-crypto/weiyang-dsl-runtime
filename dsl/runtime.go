package dsl

import (
	"fmt"
	"time"
)

// RuntimeOption 用于配置 Runtime。
type RuntimeOption func(*Runtime)

// WithExecutionContext 显式注入一次执行上下文（用于恢复/继续）。
func WithExecutionContext(ctx *ExecutionContext) RuntimeOption {
	return func(r *Runtime) { r.Ctx = ctx }
}

// WithExpressionEngine 覆盖默认的表达式引擎。显式注入的引擎会同步到执行
// 上下文(Step/分支求值统一读 Ctx.Engine),否则自定义引擎会被上下文创建时
// 绑定的默认引擎静默屏蔽。
func WithExpressionEngine(engine ExpressionEngine) RuntimeOption {
	return func(r *Runtime) {
		r.Engine = engine
		r.engineExplicit = true
	}
}

// WithOrchestrator 注入副作用编排器（自带重试语义）。
func WithOrchestrator(o *CommandOrchestrator) RuntimeOption {
	return func(r *Runtime) { r.Orchestrator = o }
}

// WithJournal 绑定确定性内核的记账出口(见 journal.go)。nil 之外的上下文
// (WithExecutionContext 注入)也会在 NewRuntime 末尾统一接到该 Journal。
func WithJournal(j Journal) RuntimeOption {
	return func(r *Runtime) { r.Journal = j }
}

// WithAutoCompensate 开启失败自动补偿:实例进入 failed 时按 undo 栈逆序发射
// 补偿命令(副作用须声明 compensation 才会入栈)。
func WithAutoCompensate() RuntimeOption {
	return func(r *Runtime) { r.AutoCompensate = true }
}

// maxBranchSteps / maxDrainSteps 限制自动推进的最大步数，防止死循环。
const (
	maxBranchSteps = 200
	maxDrainSteps  = 2000
	// defaultMaxNodeVisits 是单实例内单个节点的默认执行次数上限:比 maxDrainSteps
	// 更前置的熔断——失控环路在打满 drain 步数前,先在"反复经过同一节点"上被
	// 拦下,避免每圈都真实执行的副作用打爆下游业务。
	defaultMaxNodeVisits = 500
)

// Runtime 是 DSL 真正的运行器（用户建议第 1 / 2 / 7 / 8 点的落地）。
//
// Executor（Step）只回答"应该发生什么"；Runtime 负责：
//   - 维护 ExecutionContext 与生命周期状态机（pending→running→waiting→resume→completed/failed）
//   - 通过 SideEffectExecutor 真正执行副作用（重试/幂等交给执行器与编排器）
//   - 用事件 ID 做幂等去重，容忍消息重试
//   - 编排 parallel fork/join 的分支收敛
//   - 维护 v2 契约：等待槽(时间)、undo 栈(补偿)、节点访问计数(幂等键)
//
// 并发契约:单个实例的推进入口(Start/Feed/WakeDue/Compensate)不是并发安全的,
// 宿主必须对同一实例串行化调用(典型做法:宿主持有 per-instance 锁或按
// InstanceID 分片投递)。ExecutionContext 上的细粒度锁(TryConsumeEvent/
// Snapshot 等)只保护单项簿记的原子性,不构成整体并发安全。
type Runtime struct {
	Def          *ProcessDef
	Ctx          *ExecutionContext
	Engine       ExpressionEngine
	SideEffect   SideEffectExecutor
	Orchestrator *CommandOrchestrator
	// Journal 是实例事实的追加出口(也可直接挂在 Ctx.Journal 上,二者在
	// NewRuntime 末尾对齐)。
	Journal Journal

	// AutoCompensate 开启后,实例进入 failed 时自动逆序发射补偿命令
	// (WithAutoCompensate)。默认关闭,保持 v1 行为;也可随时显式调 Compensate()。
	AutoCompensate bool

	// MaxNodeVisits 是单实例内单个节点的执行次数上限(0 = 默认 500,负数 =
	// 禁用熔断)。WithMaxNodeVisits 可配。
	MaxNodeVisits int

	// engineExplicit 标记表达式引擎是否被调用方显式指定:显式指定时必须
	// 覆盖上下文已有的默认引擎;未显式指定时保留上下文自带的引擎。
	engineExplicit bool
}

// maxNodeVisits 返回生效的节点执行次数上限。
func (r *Runtime) maxNodeVisits() int {
	switch {
	case r.MaxNodeVisits > 0:
		return r.MaxNodeVisits
	case r.MaxNodeVisits < 0:
		return int(^uint(0) >> 1) // 最大 int:禁用熔断
	default:
		return defaultMaxNodeVisits
	}
}

// visitExceeded 判断节点执行次数是否已达熔断上限。
func (r *Runtime) visitExceeded(nodeID string) bool {
	if nodeID == "" || r.MaxNodeVisits < 0 {
		return false
	}
	return r.Ctx.VisitOf(nodeID) >= r.maxNodeVisits()
}

// WithMaxNodeVisits 设置单节点执行次数熔断上限(默认 500;负数禁用)。
func WithMaxNodeVisits(n int) RuntimeOption {
	return func(r *Runtime) { r.MaxNodeVisits = n }
}

// NewRuntime 创建绑定 def 的 Runtime。sideEffects 可为 nil（仅做迁移不落副作用）。
func NewRuntime(def *ProcessDef, sideEffects SideEffectExecutor, opts ...RuntimeOption) *Runtime {
	if sideEffects == nil {
		sideEffects = NewInMemorySideEffectExecutor()
	}
	engine := ExpressionEngine(DefaultExpressionEngine)
	r := &Runtime{
		Def:        def,
		Engine:     engine,
		SideEffect: sideEffects,
		Ctx:        NewExecutionContext(def, "", ""),
	}
	for _, o := range opts {
		o(r)
	}
	if r.Orchestrator == nil {
		r.Orchestrator = &CommandOrchestrator{Executor: sideEffects}
	}
	// 引擎单一事实源：无论注入顺序如何，最终保证上下文持有可用引擎。
	if r.Engine == nil {
		r.Engine = DefaultExpressionEngine
	}
	if r.Ctx != nil && (r.engineExplicit || r.Ctx.Engine == nil) {
		r.Ctx.Engine = r.Engine
	}
	// Journal 单一事实源:无论 WithJournal 与 WithExecutionContext 的注入顺序,
	// 上下文最终持有 Runtime 的 Journal。
	if r.Journal != nil && r.Ctx != nil && r.Ctx.Journal == nil {
		r.Ctx.Journal = r.Journal
	}
	if r.Ctx != nil && r.Ctx.Journal != nil && r.Journal == nil {
		r.Journal = r.Ctx.Journal
	}
	if r.Journal == nil && r.Ctx != nil && def != nil {
		for _, n := range def.Nodes {
			if n != nil && n.Ai != nil && len(n.Ai.Tools) > 0 {
				r.Journal = NewMemoryJournal()
				r.Ctx.Journal = r.Journal
				break
			}
		}
	}
	return r
}

// Start 启动流程：从 StartNode 起按给定事件推进，副作用由 Executor 声明、Runtime 执行。
func (r *Runtime) Start(instanceID, executionID string, vars map[string]interface{}, ev Event) *ExecutionResult {
	r.Ctx.InstanceID = instanceID
	r.Ctx.ExecutionID = executionID
	// 开始时间与 OccStarted 载荷共用同一时刻:折叠/恢复据此精确复现
	// StartedAt,而不是取恢复当时的墙钟。
	startedAt := time.Now()
	r.Ctx.StartedAt = startedAt
	r.Ctx.record(OccStarted, func(o *Occurrence) {
		o.InstanceID = instanceID
		o.ExecutionID = executionID
		o.Time = startedAt
	})
	if vars != nil {
		for k, v := range vars {
			r.Ctx.SetVariable(k, v)
		}
	}
	if !r.Ctx.AcceptEvent(ev) {
		res := &ExecutionResult{}
		res.Errors = append(res.Errors, fmt.Errorf("idempotency: duplicate start event %q ignored", ev.ID))
		return res
	}
	r.Ctx.CurrentNode = r.Def.StartNode
	r.Ctx.record(OccNodeSet, func(o *Occurrence) { o.NodeID = r.Def.StartNode })
	r.Ctx.setStatus(StatusRunning)
	return r.drain(&ExecutionResult{})
}

// Run 推进当前上下文，直至到达等待点或终止节点（含 parallel fork/join）。
func (r *Runtime) Run() *ExecutionResult {
	return r.drain(&ExecutionResult{})
}

// drain 自动推进线性/分支迁移，直到遇到等待节点、完成或出错。
func (r *Runtime) drain(res *ExecutionResult) *ExecutionResult {
	for i := 0; i < maxDrainSteps; i++ {
		if r.visitExceeded(r.Ctx.CurrentNode) {
			res.Errors = append(res.Errors, fmt.Errorf(
				"node %q exceeded %d visits; runaway loop", r.Ctx.CurrentNode, r.maxNodeVisits()))
			r.Ctx.setStatus(StatusFailed)
			r.onFailure(res)
			return res
		}
		stepRes := Step(r.Def, r.Ctx)
		criticalFailed := r.dispatchSideEffects(stepRes.SideEffects)
		mergeResult(res, stepRes)
		if len(stepRes.Errors) > 0 {
			r.onFailure(res)
			return res
		}
		// critical 副作用失败 = 节点失败:流程不允许带着未发生的业务动作前进。
		if len(criticalFailed) > 0 {
			res.Errors = append(res.Errors, criticalFailureError(criticalFailed))
			r.Ctx.setStatus(StatusFailed)
			r.onFailure(res)
			return res
		}
		for _, a := range stepRes.NextActions {
			if a.Type == "run_branch" {
				return r.runParallelMode(res)
			}
		}
		if stepRes.Transition != nil && stepRes.Transition.Status == "completed" {
			return res
		}
		if node := r.Def.Nodes[r.Ctx.CurrentNode]; isWaitingNode(node) {
			// 停靠:登记等待槽(timer/deadline/scope);ai 节点在此发出推理请求。
			r.parkInstance(node, res)
			r.Ctx.setStatus(StatusWaiting)
			return res
		}
	}
	res.Errors = append(res.Errors, fmt.Errorf("drain exceeded %d steps; possible runaway loop", maxDrainSteps))
	r.Ctx.setStatus(StatusFailed)
	r.onFailure(res)
	return res
}

// Feed 以外部事件恢复一个 waiting 实例（线性或并行分支）。
//
// 事件投递语义(修复:事件不再被"先消费后路由"烧掉):
//   - 终端状态的实例拒绝新事件;
//   - 线性等待节点不接受的事件:不消费、不推进、实例保持 waiting;
//   - 并行分支无一接受的事件:回滚消费(ReleaseEvent),重投递仍有机会被处理。
//
// 归属契约(M1):
//   - 推理归属提升(W2):事件是停靠 ai 节点的回调且载荷声明 model 归属三元组
//     时,引擎把它固化为模型 principal(宿主显式给出的 Event.Principal 优先);
//   - 强制点(W2):要求归属的节点(RequirePrincipal)上,缺 principal(或
//     ai 节点缺完整模型归属)的决策被结构性拒绝——不消费、不入账、错误可见
//     (ErrPrincipalRequired)、实例保持等待;补上归属的同一事件可重投。
//     并行分支上的决策归属强制在 W3(M1c)补全。
func (r *Runtime) Feed(ev Event) *ExecutionResult {
	res := &ExecutionResult{}

	if isTerminalStatus(r.Ctx.Status) {
		res.Errors = append(res.Errors, fmt.Errorf(
			"instance %q is already terminal (%s); event %q ignored",
			r.Ctx.InstanceID, r.Ctx.Status, ev.Name))
		return res
	}

	// 归属提升(M1 W2):载荷携带的推理归属 → 事件的模型 principal。
	r.attributeAICallback(&ev)

	// 线性等待实例:事件不被当前停靠节点接受时,原样退回(不消费、不失败)。
	if r.Ctx.Status == StatusWaiting && len(r.Ctx.Scopes) == 0 {
		if node := r.Def.Nodes[r.Ctx.CurrentNode]; isWaitingNode(node) {
			if !nodeAcceptsEvent(node, ev.Name) {
				res.Errors = append(res.Errors, fmt.Errorf(
					"event %q is not handled by waiting node %q; instance stays waiting", ev.Name, node.ID))
				return res
			}
			// 强制点(M1 W2):无主的决策不允许落账(结构性拒绝,非静默)。
			if node.RequirePrincipal && !validDecisionPrincipal(node, ev.Principal) {
				res.Errors = append(res.Errors, fmt.Errorf(
					"decision on node %q requires %s; event %q rejected (not recorded): %w",
					node.ID, principalRequirement(node), ev.Name, ErrPrincipalRequired))
				return res
			}
		}
	}

	// 并行分支强制点(M1c):必须在 AcceptEvent 之前检查,否则缺归属事件会先
	// 被 OccEventConsumed 落账,再由分支路由发现问题,违背结构性拒绝语义。
	if err := r.validateBranchPrincipal(ev); err != nil {
		res.Errors = append(res.Errors, err)
		return res
	}

	if err := r.matchToolRequest(ev); err != nil {
		res.Errors = append(res.Errors, err)
		return res
	}
	if !r.Ctx.AcceptEvent(ev) {
		res.Errors = append(res.Errors, fmt.Errorf("idempotency: duplicate event %q ignored", ev.ID))
		return res
	}

	scope := r.Ctx.ActiveScope()
	if scope != nil && !scope.satisfied() {
		routed := false
		for _, b := range scope.Branches {
			if b.Status == StatusWaiting {
				// 分支推进产生的副作用与错误全部并入本次结果，不再丢弃。
				if _, tool := ev.Payload["tool"]; tool {
					if w := r.Ctx.Waitings[b.ID]; w == nil || w.Kind != waitKindAI || w.RequestID != ev.Payload["request_id"] {
						continue
					}
				}
				if r.feedBranch(scope, b, res) {
					routed = true
				}
			}
		}
		// 收敛达成、全部分支结束（可能无一成功）、或 fail 策略触发，
		// 统一交给收敛判定。
		if scope.satisfied() ||
			scope.doneCount() == len(scope.Branches) ||
			(scope.OnFail == "fail" && scope.failedCount() > 0) {
			return r.settleScope(scope, res)
		}
		if r.enforceScopeTimeout(scope) {
			res.Errors = append(res.Errors, fmt.Errorf("parallel scope %q timed out", scope.ID))
			return res
		}
		if !routed {
			res.Errors = append(res.Errors, fmt.Errorf("event %q was not handled by any waiting branch", ev.Name))
			// 事件没有驱动任何迁移:回滚消费,让重投递仍有被处理的机会。
			r.Ctx.ReleaseEvent(ev.ID)
		}
		r.Ctx.setStatus(StatusWaiting)
		return res
	}

	// 实例级事件推进:离开等待点,清除其等待槽(deadline 不再触发)。
	if w := r.Ctx.Waitings[instanceSlot]; w != nil && w.Kind == waitKindAI {
		if node := r.Def.Nodes[w.NodeID]; node != nil && ev.Name == aiEventName(node) && r.handleTool(node, instanceSlot, res) {
			return res
		}
	}
	r.clearWaiting(instanceSlot)
	return r.drain(res)
}

// validateBranchPrincipal 在并行分支事件消费前执行 M1c 强制校验。
func (r *Runtime) validateBranchPrincipal(ev Event) error {
	for _, scope := range r.Ctx.Scopes {
		for _, branch := range scope.Branches {
			if branch.Status != StatusWaiting {
				continue
			}
			node := r.Def.Nodes[branch.CurrentNode]
			if node == nil || !node.RequirePrincipal || !nodeAcceptsEvent(node, ev.Name) {
				continue
			}
			if !validDecisionPrincipal(node, ev.Principal) {
				return fmt.Errorf("decision on branch %q node %q requires %s; event %q rejected (not recorded): %w",
					branch.ID, node.ID, principalRequirement(node), ev.Name, ErrPrincipalRequired)
			}
		}
	}
	return nil
}

// attributeAICallback 把 ai 回调载荷携带的推理归属(model / version /
// prompt_version,由宿主作为**数据**传入——原则 3)提升为事件的模型 principal,
// 之后随 W1 机制入账(Occurrence.Actor)并逐字段折叠复现。
//
// 生效条件(全部满足):事件尚未携带 principal(宿主显式归属优先)、载荷声明了
// model、且事件名确实命中某个正在停靠 ai 节点的回调事件(线性主槽或并行分支槽)
// ——最后一道检查避免载荷键偶发碰撞把无关事件误归属给模型。
func (r *Runtime) attributeAICallback(ev *Event) {
	if ev.Principal != nil {
		return
	}
	result := parseAIResult(ev.Payload)
	if result.Model == "" || !r.awaitingAICallback(ev.Name) {
		return
	}
	ev.Principal = &Principal{
		Kind:          PrincipalModel,
		ID:            result.Model,
		Model:         result.Model,
		ModelVersion:  result.ModelVersion,
		PromptVersion: result.PromptVersion,
	}
}

// awaitingAICallback 判断事件名是否命中某个正在停靠 ai 节点的回调事件。
func (r *Runtime) awaitingAICallback(eventName string) bool {
	if r.Ctx.Waitings[instanceSlot] != nil {
		if node := r.Def.Nodes[r.Ctx.CurrentNode]; node != nil &&
			node.Type == "ai" && eventName == aiEventName(node) {
			return true
		}
	}
	for _, scope := range r.Ctx.Scopes {
		for _, b := range scope.Branches {
			if b.Status != StatusWaiting || r.Ctx.Waitings[b.ID] == nil {
				continue
			}
			if node := r.Def.Nodes[b.CurrentNode]; node != nil &&
				node.Type == "ai" && eventName == aiEventName(node) {
				return true
			}
		}
	}
	return false
}

// parkInstance 停靠实例级等待点:登记等待槽;ai 节点每次到达都发出推理请求
// (命令幂等键含节点访问序号,崩溃后经 outbox 补投,不会丢失或重复推理)。
func (r *Runtime) parkInstance(node *Node, res *ExecutionResult) {
	if node.Type == "ai" {
		r.Ctx.IncrVisit(node.ID)
	}
	r.parkWaiting(instanceSlot, node)
	if node.Type == "ai" {
		r.emitAIRequest(node, instanceSlot, res, nil)
	}
}

// emitAIRequest 派发 ai 节点的推理命令(自动获得 outbox 记账)。请求命令的
// 幂等键回写等待槽并进入载荷(request_id):并行分支的结果回调据此精确关联。
func (r *Runtime) emitAIRequest(node *Node, slotKey string, res *ExecutionResult, previous map[string]interface{}) {
	// 命令 ID 与 ToCommand 同构(含访问序号与分支后缀),先算出以便写入载荷。
	cmdID := aiRequestCommandID(r.Ctx.ExecutionID, node.ID, r.Ctx.VisitOf(node.ID), slotKey)
	raw, err := buildAIRequest(node, r.Ctx.Variables, cmdID, previous)
	if err != nil {
		res.Errors = append(res.Errors, fmt.Errorf("ai node %q: build request: %w", node.ID, err))
		r.Ctx.setStatus(StatusFailed)
		return
	}
	// 请求命令 ID 记入等待槽(第二次 waiting_set 落账),回调按它精确投递。
	if w := r.Ctx.Waitings[slotKey]; w != nil {
		w.RequestID = cmdID
		wcp := *w
		r.Ctx.record(OccWaitingSet, func(o *Occurrence) {
			o.Slot = slotKey
			o.Waiting = &wcp
		})
	}
	r.deliver(SideEffectCommand{
		ID:      cmdID,
		NodeID:  node.ID,
		Type:    aiCommandType(node),
		Target:  aiCommandTarget(node),
		Payload: raw,
	})
}

// isTerminalStatus 判断实例是否已进入不可再推进的终态。
func isTerminalStatus(s ExecutionStatus) bool {
	switch s {
	case StatusCompleted, StatusFailed, StatusCanceled, StatusTimedOut:
		return true
	default:
		return false
	}
}

// nodeAcceptsEvent 判断等待节点是否声明了对该事件的响应路径:显式事件匹配,
// ai 节点的回调事件,或存在 when 条件(交由执行期求值裁定)。
// timer 例外:它是纯时间驱动节点,不接受任何外部事件——否则一个无关事件会
// 被消费、清掉等待槽并把节点打成 failed,timer 永远不再唤醒。
func nodeAcceptsEvent(node *Node, eventName string) bool {
	if node.Type == "ai" {
		return eventName == aiEventName(node)
	}
	if node.Type == "timer" {
		return false
	}
	for _, tr := range node.Transitions {
		if tr.Event == eventName || tr.When != "" {
			return true
		}
	}
	return false
}

// runParallelMode fork 之后推进所有分支，直至各分支等待/终止/汇合。
func (r *Runtime) runParallelMode(res *ExecutionResult) *ExecutionResult {
	scope := r.Ctx.ActiveScope()
	if scope == nil {
		res.Errors = append(res.Errors, fmt.Errorf("no active parallel scope"))
		r.Ctx.setStatus(StatusFailed)
		return res
	}
	for _, b := range scope.Branches {
		r.advanceBranch(scope, b, res)
	}
	return r.settleScope(scope, res)
}

// settleScope 按 fork/join 语义对作用域做收敛/失败/继续等待的统一判定。
// 提取自 runParallelMode,供单分支被事件/唤醒推进后的复判共用(Feed / fireWaiting)。
func (r *Runtime) settleScope(scope *ParallelScope, res *ExecutionResult) *ExecutionResult {
	// 失败策略 onFail=fail：任一分支失败即取消其余分支、实例失败（fail-fast）。
	failed := scope.failedCount()
	if scope.OnFail == "fail" && failed > 0 {
		r.cancelPendingBranches(scope)
		r.popScope()
		r.Ctx.setStatus(StatusFailed)
		res.Errors = append(res.Errors, fmt.Errorf(
			"parallel scope %q failed (onFail=fail): %d branch(es) failed", scope.ID, failed))
		r.onFailure(res)
		return res
	}

	// 全部分支已结束但无一成功：any / n_of_m 无法收敛，实例失败（不允许
	// "失败也算 partial success"）。
	if scope.doneCount() == len(scope.Branches) && !scope.satisfied() {
		r.popScope()
		r.Ctx.setStatus(StatusFailed)
		res.Errors = append(res.Errors, fmt.Errorf(
			"parallel scope %q cannot converge: no branch succeeded", scope.ID))
		r.onFailure(res)
		return res
	}

	if scope.satisfied() {
		if err := r.completeParallel(res); err == nil && r.Ctx.Status == StatusRunning {
			// 自动推导的汇合点可能本身就要等待。最后一个分支的事件
			// 已被消费,不能再次用于驱动汇合点的决策。
			if node := r.Def.Nodes[r.Ctx.CurrentNode]; isWaitingNode(node) {
				r.parkInstance(node, res)
				r.Ctx.setStatus(StatusWaiting)
				return res
			}
			return r.drain(res)
		}
		return res
	}

	if r.enforceScopeTimeout(scope) {
		res.Errors = append(res.Errors, fmt.Errorf("parallel scope %q timed out", scope.ID))
		return res
	}
	r.Ctx.setStatus(StatusWaiting)
	return res
}

// advanceBranch 自动推进一条分支到等待点 / join / 终止节点。
// 分支路径同样执行 v2 数据契约:进入节点求值 Input,离开节点应用 Output。
func (r *Runtime) advanceBranch(scope *ParallelScope, branch *BranchState, res *ExecutionResult) {
	if branch.Done {
		return
	}
	engine := r.Ctx.engine()
	for step := 0; step < maxBranchSteps; step++ {
		node := r.Def.Nodes[branch.CurrentNode]
		if node == nil {
			branch.Status = StatusFailed
			branch.Done = true
			r.journalBranch(scope.ForkNode, branch)
			// continue 策略下分支失败被容忍（由 join 按 parallel_failed 路由补偿），
			// 只有 fail 策略才把失败上抛为顶层错误。
			if scope.OnFail == "fail" {
				res.Errors = append(res.Errors, fmt.Errorf("branch %q current node not found", branch.CurrentNode))
			}
			return
		}
		// 单节点执行次数熔断(与实例级 drain 一致)。
		if r.visitExceeded(node.ID) {
			branch.Status = StatusFailed
			branch.Done = true
			r.journalBranch(scope.ForkNode, branch)
			if scope.OnFail == "fail" {
				res.Errors = append(res.Errors, fmt.Errorf(
					"node %q exceeded %d visits; runaway loop", node.ID, r.maxNodeVisits()))
			}
			return
		}
		// 命中作用域的汇合点（显式声明或静态推导）即视为该分支完成；
		// 真实 join 节点 ID 与配置无关，不再依赖哨兵值。
		if scope.JoinNode != "" && node.ID == scope.JoinNode {
			branchReachedJoin(r.Ctx, branch, node.ID)
			return
		}
		switch node.Type {
		case "end":
			branch.Done = true
			branch.Status = StatusCompleted
			branch.FinishedAt = time.Now()
			r.journalBranch(scope.ForkNode, branch)
			return
		case "join":
			branchReachedJoin(r.Ctx, branch, node.ID)
			return
		}

		if isWaitingNode(node) {
			// 分支停靠:登记等待槽;ai 节点在此发出该分支的推理请求。
			if node.Type == "ai" {
				r.Ctx.IncrVisit(node.ID)
			}
			r.parkWaiting(branch.ID, node)
			if node.Type == "ai" {
				r.emitAIRequest(node, branch.ID, res, nil)
			}
			branch.Status = StatusWaiting
			r.journalBranch(scope.ForkNode, branch)
			return
		}

		r.Ctx.IncrVisit(node.ID)
		view, err := enterNode(r.Def, r.Ctx, node, engine)

		if node.Type == "condition" {
			if err == nil {
				var next string
				next, err = evalWhenChain(node, view.merged, engine)
				if err == nil {
					if next == "" {
						// 无 when 命中且无默认分支:留在原地等事件驱动。
						branch.Status = StatusWaiting
						r.journalBranch(scope.ForkNode, branch)
						return
					}
					err = leaveNode(r.Def, r.Ctx, node, view, engine)
					if err == nil {
						if failed := r.emitNodeSideEffects(node, res); len(failed) > 0 {
							err = criticalFailureError(failed)
						} else {
							branch.CurrentNode = next
							r.journalBranch(scope.ForkNode, branch)
							continue
						}
					}
				}
			}
			branch.Status = StatusFailed
			branch.Done = true
			r.journalBranch(scope.ForkNode, branch)
			if scope.OnFail == "fail" {
				res.Errors = append(res.Errors, err)
			}
			return
		}

		// 自动节点（action/notification/start）：走第一个非空 next。
		next := ""
		for _, tr := range node.Transitions {
			if tr.Next != "" {
				next = tr.Next
				break
			}
		}
		if next == "" {
			branch.Done = true
			branch.Status = StatusWaiting // 结构性死路交由 Static Analyzer 报告
			r.journalBranch(scope.ForkNode, branch)
			return
		}
		if err == nil {
			err = leaveNode(r.Def, r.Ctx, node, view, engine)
		}
		if err == nil {
			if failed := r.emitNodeSideEffects(node, res); len(failed) > 0 {
				err = criticalFailureError(failed)
			}
		}
		if err != nil {
			branch.Status = StatusFailed
			branch.Done = true
			r.journalBranch(scope.ForkNode, branch)
			if scope.OnFail == "fail" {
				res.Errors = append(res.Errors, err)
			}
			return
		}
		branch.CurrentNode = next
		r.journalBranch(scope.ForkNode, branch)
	}
}

// feedBranch 用当前事件推进一条处于 waiting 的分支；未匹配返回 false。
// 副作用与错误并入 res（此前会被静默丢弃，违背副作用可见性）。
// 分支离开等待点时清除其等待槽,并应用节点的 Output 映射(数据契约)。
func (r *Runtime) feedBranch(scope *ParallelScope, b *BranchState, res *ExecutionResult) bool {
	node := r.Def.Nodes[b.CurrentNode]
	if node == nil {
		return false
	}
	// timer 分支:纯时间驱动,外部事件不路由到它(留给其他分支处理)。
	if node.Type == "timer" {
		return false
	}
	// ai 分支:结果回调专属处理,其他事件不识别(留给通用路由)。
	if node.Type == "ai" {
		return r.feedAI(scope, b, node, res)
	}
	r.Ctx.IncrVisit(node.ID)
	engine := r.Ctx.engine()
	view, err := enterNode(r.Def, r.Ctx, node, engine)

	next := ""
	for _, tr := range node.Transitions {
		if tr.Event == r.Ctx.CurrentEvent.Name {
			next = tr.Next
			break
		}
	}
	if node.Type == "condition" && next == "" {
		var n string
		n, err = evalWhenChain(node, view.merged, engine)
		if err == nil {
			next = n
		}
	}
	if err == nil && next == "" {
		return false
	}
	if err != nil {
		// 条件求值失败：分支失败；是否上抛取决于作用域的失败策略。
		b.Status = StatusFailed
		b.Done = true
		r.journalBranch(scope.ForkNode, b)
		if scope.OnFail == "fail" {
			res.Errors = append(res.Errors, err)
		}
		return true
	}

	// 分支被事件推进:离开等待点,deadline 不再触发;保存本次决策主体,
	// 随分支快照折叠恢复。
	b.Actor = r.Ctx.CurrentEvent.Principal.clone()
	b.TransitionReason = ""
	r.clearWaiting(b.ID)
	if err := leaveNode(r.Def, r.Ctx, node, view, engine); err != nil {
		b.Status = StatusFailed
		b.Done = true
		r.journalBranch(scope.ForkNode, b)
		if scope.OnFail == "fail" {
			res.Errors = append(res.Errors, err)
		}
		return true
	}
	if failed := r.emitNodeSideEffects(node, res); len(failed) > 0 {
		// critical 副作用失败 = 分支失败(continue 策略下随流汇合,
		// 可经 join 的 when 路由到补偿分支)。
		b.Status = StatusFailed
		b.Done = true
		r.journalBranch(scope.ForkNode, b)
		if scope.OnFail == "fail" {
			res.Errors = append(res.Errors, criticalFailureError(failed))
		}
		return true
	}
	b.CurrentNode = next
	r.journalBranch(scope.ForkNode, b)
	r.advanceBranch(scope, b, res)
	return true
}

// feedAI 处理并行分支上 ai 节点的结果回调。事件名不匹配返回 false(事件可能
// 属于其他分支)。
func (r *Runtime) feedAI(scope *ParallelScope, b *BranchState, node *Node, res *ExecutionResult) bool {
	evName := ""
	if r.Ctx.CurrentEvent != nil {
		evName = r.Ctx.CurrentEvent.Name
	}
	if evName != aiEventName(node) {
		return false
	}
	result := parseAIResult(r.Ctx.CurrentEvent.Payload)
	// 按请求精确关联:回调载荷回带 request_id 时,只投递给等待该请求的分支
	// (未回带 request_id 的结果按广播语义投递给所有等待的 ai 分支)。
	if result.RequestID != "" {
		w := r.Ctx.Waitings[b.ID]
		if w == nil || w.RequestID != result.RequestID {
			return false
		}
	}
	if r.handleTool(node, b.ID, res) {
		return true
	}
	r.Ctx.IncrVisit(node.ID)
	next, escalated, err := resolveAINextDetailed(r.Def, r.Ctx, node, result)
	if err != nil {
		b.Status = StatusFailed
		b.Done = true
		b.TransitionReason = ""
		r.journalBranch(scope.ForkNode, b)
		if scope.OnFail == "fail" {
			res.Errors = append(res.Errors, err)
		}
		return true
	}
	b.Actor = r.Ctx.CurrentEvent.Principal.clone()
	if escalated {
		b.TransitionReason = TransitionReasonAIOnError
	} else {
		b.TransitionReason = ""
	}
	r.clearWaiting(b.ID)
	b.CurrentNode = next
	r.journalBranch(scope.ForkNode, b)
	r.advanceBranch(scope, b, res)
	return true
}

// advanceTimerBranch 在分支上的 timer 到点后按 when 路由 + 默认分支前进
// (与实例级 Step 的 timer 语义对齐)。分支不能停在 timer 上重新停靠计时,
// 否则到点后只会反复登记新等待槽,永远无法离开(timer 的前进不需要外部事件)。
func (r *Runtime) advanceTimerBranch(scope *ParallelScope, b *BranchState, node *Node, res *ExecutionResult) {
	engine := r.Ctx.engine()
	r.Ctx.IncrVisit(node.ID)
	view, err := enterNode(r.Def, r.Ctx, node, engine)
	var next string
	if err == nil {
		next, err = evalWhenChain(node, view.merged, engine)
		if err == nil && next == "" {
			err = fmt.Errorf("timer node %q has no matching when branch or default transition", node.ID)
		}
	}
	if err == nil {
		err = leaveNode(r.Def, r.Ctx, node, view, engine)
	}
	if err != nil {
		b.Status = StatusFailed
		b.Done = true
		r.journalBranch(scope.ForkNode, b)
		if scope.OnFail == "fail" {
			res.Errors = append(res.Errors, err)
		}
		return
	}
	if failed := r.emitNodeSideEffects(node, res); len(failed) > 0 {
		err = criticalFailureError(failed)
		b.Status = StatusFailed
		b.Done = true
		r.journalBranch(scope.ForkNode, b)
		if scope.OnFail == "fail" {
			res.Errors = append(res.Errors, err)
		}
		return
	}
	b.CurrentNode = next
	r.journalBranch(scope.ForkNode, b)
	r.advanceBranch(scope, b, res)
}

// criticalFailureError 把 critical 副作用失败归一为节点失败错误。
func criticalFailureError(failed []SideEffectCommand) error {
	return fmt.Errorf("critical side effect %q on node %q failed", failed[0].ID, failed[0].NodeID)
}

// completeParallel 在收敛条件满足后弹出作用域，并从真实 join 节点继续前向迁移：
//   - any / n_of_m 收敛时，仍在等待的分支不再需要，标记取消（partial success）；
//   - 失败分支数写入变量 parallel_failed，join 可用 when 路由到补偿分支；
//   - 无汇合点（各分支在各自终态结束）时整体判定完成。
func (r *Runtime) completeParallel(res *ExecutionResult) error {
	scope := r.Ctx.ActiveScope()
	if scope == nil {
		return fmt.Errorf("no active parallel scope to complete")
	}
	if scope.Mode == "any" || scope.Mode == "n_of_m" {
		r.cancelPendingBranches(scope)
	}
	failed := scope.failedCount()
	// 汇合摘要变量：join 节点可声明 { "when": "parallel_failed > 0", "next": "compensate" }。
	r.Ctx.SetVariable("parallel_failed", failed)

	popped := r.popScope()
	if popped == nil {
		return fmt.Errorf("no active parallel scope to complete")
	}
	joinNode := popped.JoinNode
	// 兼容历史哨兵值："join" 仅在确有同名节点时视为真实汇合点。
	if joinNode == "" || (joinNode == "join" && r.Def.Nodes["join"] == nil) {
		r.Ctx.setStatus(StatusCompleted)
		res.Transition = &StateTransition{From: popped.ForkNode, Status: "joined"}
		res.NextActions = append(res.NextActions, NextAction{Type: "complete"})
		return nil
	}

	r.Ctx.CurrentNode = joinNode
	r.Ctx.record(OccNodeSet, func(o *Occurrence) { o.NodeID = joinNode })
	r.Ctx.setStatus(StatusRunning)
	return nil
}

// popScope 弹出当前作用域并同步清理其收敛超时等待槽。
func (r *Runtime) popScope() *ParallelScope {
	s := r.Ctx.PopScope()
	if s != nil {
		r.clearWaiting(scopeSlotID(s.ForkNode))
	}
	return s
}

// cancelPendingBranches 把仍在等待/运行的分支标记为取消并结束（用于 any/n_of_m
// 收敛后的分支清理，以及 onFail=fail 的 fail-fast 取消）。
func (r *Runtime) cancelPendingBranches(scope *ParallelScope) {
	for _, b := range scope.Branches {
		if !b.Done {
			b.Done = true
			b.Status = StatusCanceled
			b.FinishedAt = time.Now()
			r.journalBranch(scope.ForkNode, b)
		}
	}
}

// applyWaitingState 依据当前节点类型决定实例是继续运行还是等待外部事件。
func (r *Runtime) applyWaitingState() {
	if r.Ctx.Status == StatusCompleted || r.Ctx.Status == StatusFailed {
		return
	}
	if isWaitingNode(r.Def.Nodes[r.Ctx.CurrentNode]) {
		r.Ctx.setStatus(StatusWaiting)
		return
	}
	r.Ctx.setStatus(StatusRunning)
}

// enforceScopeTimeout 在并行 scope 超过超时时将实例置为 timed_out。返回是否超时。
func (r *Runtime) enforceScopeTimeout(scope *ParallelScope) bool {
	if scope == nil || scope.Timeout <= 0 || scope.satisfied() {
		return false
	}
	if scope.elapsed() > scope.Timeout {
		r.Ctx.setStatus(StatusTimedOut)
		return true
	}
	return false
}

// emitNodeSideEffects 把节点声明的副作用提升为命令并交付给执行器。
// 返回 critical 且执行失败的命令(调用方据此把节点/分支置为失败);
// 非 critical 失败仅落账,由死信视图(FailedCommands)与宿主对账兜底。
func (r *Runtime) emitNodeSideEffects(node *Node, res *ExecutionResult) []SideEffectCommand {
	if node == nil || len(node.SideEffects) == 0 {
		return nil
	}
	cmds := make([]SideEffectCommand, 0, len(node.SideEffects))
	for i, se := range node.SideEffects {
		cmds = append(cmds, ToCommand(se, r.Ctx, node.ID, i))
	}
	res.SideEffects = append(res.SideEffects, cmds...)
	return r.dispatchSideEffects(cmds)
}

// dispatchSideEffects 交付命令给 SideEffectExecutor / Orchestrator 真正执行,
// 并把成功且声明了补偿的副作用登记进 undo 栈(行为契约)。
// 记账:命令派发(issued)先于执行落账,结果(result)随后落账——进程在两者
// 之间崩溃时,日志的 outbox 视图能发现未解决命令并安全重投递。
// 返回 critical 且执行失败的命令(skipped = 幂等重放,不算失败)。
func (r *Runtime) dispatchSideEffects(cmds []SideEffectCommand) []SideEffectCommand {
	var criticalFailed []SideEffectCommand
	for _, c := range cmds {
		result := r.deliver(c)
		if c.Critical && result.Status != "completed" && result.Status != "skipped" {
			criticalFailed = append(criticalFailed, c)
		}
	}
	return criticalFailed
}

// deliver 派发单个命令:记账 issued → 执行 → 记账 result → 补偿入栈。
func (r *Runtime) deliver(cmd SideEffectCommand) SideEffectResult {
	if cmd.Type == ToolCommandType {
		return SideEffectResult{CommandID: cmd.ID, Status: "failed", Permanent: true, Error: fmt.Errorf("reserved command type %q", cmd.Type)}
	}
	return r.deliverCharged(cmd, nil)
}

func (r *Runtime) deliverCharged(cmd SideEffectCommand, charge *ToolCharge) SideEffectResult {
	if charge != nil && r.Ctx.JournalErr != nil {
		return SideEffectResult{Status: "failed", Error: r.Ctx.JournalErr}
	}
	r.Ctx.record(OccCommandIssued, func(o *Occurrence) {
		o.ToolCharge = charge
		if charge != nil {
			o.Actor = r.Ctx.CurrentEvent.Principal.clone()
		}
		cp := cmd
		o.Command = &cp
	})
	if charge != nil {
		if r.Ctx.JournalErr != nil {
			return SideEffectResult{Status: "failed", Error: r.Ctx.JournalErr}
		}
		r.Ctx.ToolCharges = append(r.Ctx.ToolCharges, *charge)
	}
	return r.executeIssued(cmd)
}

// executeIssued also handles delivery of pending, already reserved outbox commands.
func (r *Runtime) executeIssued(cmd SideEffectCommand) SideEffectResult {
	var result SideEffectResult
	if r.Orchestrator != nil {
		result = r.Orchestrator.Execute(r.Ctx, cmd)
	} else if r.SideEffect != nil {
		result = r.SideEffect.Handle(r.Ctx, cmd)
	} else {
		return result
	}
	r.Ctx.SideEffectResults = append(r.Ctx.SideEffectResults, result)
	r.Ctx.record(OccCommandResult, func(o *Occurrence) {
		o.CommandID = cmd.ID
		o.Result = result.Status
		o.Outcome = result.Outcome
		if result.Error != nil {
			o.ErrText = result.Error.Error()
		}
	})
	r.recordCompensation(cmd, result)
	return result
}

// journalBranch 记账一次分支状态变化(整体快照,折叠时整块替换)。
func (r *Runtime) journalBranch(forkNode string, b *BranchState) {
	if r.Ctx.Journal == nil {
		return
	}
	cp := *b
	r.Ctx.record(OccBranchUpdated, func(o *Occurrence) {
		o.NodeID = forkNode
		o.Branch = &cp
	})
}

// SideEffectResults 返回已交付的所有副作用执行结果（观测用）。
func (r *Runtime) SideEffectResults() []SideEffectResult {
	out := make([]SideEffectResult, len(r.Ctx.SideEffectResults))
	copy(out, r.Ctx.SideEffectResults)
	return out
}

// Snapshot 返回当前上下文的一份快照。
func (r *Runtime) Snapshot() *ExecutionContext { return r.Ctx.Snapshot() }

// Savepoint 把当前执行上下文序列化为 JSON，用于崩溃恢复、跨进程迁移或审计留档。
// 与 Snapshot 的区别：Savepoint 产物可落盘/入队，恢复后幂等去重表仍在，
// 同一事件重放依旧被拒绝（真正闭合"暂停 → 等待事件 → 恢复"的生命周期）。
func (r *Runtime) Savepoint() ([]byte, error) { return r.Ctx.MarshalJSON() }

// RestoreExecutionContext 从 Savepoint 产物恢复一个可继续执行的上下文，
// 之后用 WithExecutionContext 注入新 Runtime 继续 Feed。
func RestoreExecutionContext(data []byte) (*ExecutionContext, error) {
	ctx := &ExecutionContext{}
	if err := ctx.UnmarshalJSON(data); err != nil {
		return nil, fmt.Errorf("restore execution context: %w", err)
	}
	return ctx, nil
}

// Status 返回实例当前状态。
func (r *Runtime) Status() ExecutionStatus { return r.Ctx.Status }

// JournalError 返回最近一次记账失败。Journal 是 WAL 语义:失败应被宿主视为
// 致命(审计/恢复链路已断裂),引擎不静默吞掉。
func (r *Runtime) JournalError() error { return r.Ctx.JournalErr }

// isWaitingNode 判断该类型节点需要外部事件或时间驱动（阻塞点）。
func isWaitingNode(node *Node) bool {
	if node == nil {
		return false
	}
	switch node.Type {
	case "approval", "subprocess", "timer", "ai":
		return true
	default:
		return false
	}
}

func mergeResult(dst, src *ExecutionResult) {
	if src == nil {
		return
	}
	if src.Transition != nil {
		dst.Transition = src.Transition
	}
	dst.Events = append(dst.Events, src.Events...)
	dst.SideEffects = append(dst.SideEffects, src.SideEffects...)
	dst.Errors = append(dst.Errors, src.Errors...)
	dst.NextActions = append(dst.NextActions, src.NextActions...)
}
