package dsl

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"
)

// journal.go 实现确定性内核(阶段 1:事件溯源)。
//
// 引擎的每一次状态变更都以不可变"事实"(Occurrence)追加进日志(Journal);
// 实例状态是"折叠日志"的产物:状态 = fold(日志)。由此一次拿到四样能力:
//
//   - 无损恢复:日志即真相,任意进程/机器可从日志重建可继续执行的上下文;
//   - 时间旅行:FoldTo 可重建任意历史时刻的实例状态;
//   - 完整审计:谁在何时消费了什么事件、走了哪条迁移、派发了什么命令、结果如何;
//   - Outbox 视图:PendingCommands 找出"已派发但未 resolved"的命令,配合命令
//     幂等键即得"至少一次 + 幂等"投递语义(持久化 Journal 是阶段 2)。
//
// 记账契约:
//   - Journal 为 nil 时引擎行为与既往完全一致(零开销、向后兼容);
//   - Append 由实例的执行 goroutine 调用(见 Runtime 并发契约),实现方需保证
//     跨实例并发安全(如同一个数据库);Append 失败视为致命(类似 WAL),
//     引擎记入 JournalErr 并在后续结果中可见,不静默吞掉。
//   - 归属契约(M1):事件可携带 Principal(谁提交/谁审批/哪个模型推理),被接受
//     的事件以 Occurrence.Actor 入账并随日志逐字段折叠复现;内核只记录归属,
//     不做身份校验。强制点(W2):声明 RequirePrincipal 的决策节点上,缺 principal
//     (或 ai 节点缺完整模型归属)的决策被结构性拒绝——不消费、不入账、错误
//     可见(ErrPrincipalRequired),绝不无主落账。
//   - 折叠精确性由性质测试保证:任意流程执行后,从空日志折叠出的上下文与
//     活上下文逐字段一致(journal_test.go 的场景断言 + fold_property_test.go
//     的随机性质测试)。

// OccKind 标识一笔事实的类型。
type OccKind int

const (
	OccStarted            OccKind = iota // 实例/执行 ID 绑定(Start)
	OccEventConsumed                     // 事件被接受(含引擎自产的 wake 事件)
	OccEventReleased                     // 事件消费被回滚(未驱动任何迁移)
	OccNodeVisited                       // 节点执行计数 +1(幂等键的确定性来源)
	OccTransition                        // 前向迁移 from→to(节点与 running 状态随之确定)
	OccNodeSet                           // 直接落点(completeParallel 汇合后的 join 节点等)
	OccStatus                            // 生命周期状态变更
	OccVariableSet                       // 流程变量写入(output 映射、汇总变量、注入变量)
	OccScopePushed                       // parallel 作用域压栈(含压栈时刻的分支快照)
	OccScopePopped                       // parallel 作用域弹出
	OccBranchUpdated                     // 分支状态快照(移动/等待/失败/汇合/取消)
	OccWaitingSet                        // 等待槽登记(timer/deadline/scope 超时)
	OccWaitingCleared                    // 等待槽清除
	OccWoke                              // 时间驱动的唤醒生效(引擎自产迁移)
	OccCommandIssued                     // 副作用命令派发(outbox 的"已发出")
	OccCommandResult                     // 副作用命令结果(outbox 的"已解决")
	OccCompensationPushed                // 补偿入 undo 栈
	OccCompensationFired                 // 补偿发射(undo 条目标记 Done)

	// 定义级事实(M2 Attributed Rules):规则变更的记账,与实例级日志分账——
	// InstanceID/ExecutionID 恒空,DefID/DefVersion 携带定义键。激活即事实:
	// draft → active 的跃迁与"谁批的"一起入账,规则行为的变更史由此可审。
	OccDefActivated // 定义版本激活(draft → active)
	OccToolBlocked  // Tool rejection and its reason
	OccAIBlocked    // Invalid final choice or output schema
)

// 迁移成因的规范取值:Occurrence.TransitionReason 与 BranchState.TransitionReason
// 共用。compare 指标只信显式原因,不再用 from/to 猜测"是不是 onError 升级"。
const (
	// TransitionReasonDeadline 是等待槽超时后的显式升级路由。
	TransitionReasonDeadline = "deadline"
	// TransitionReasonAIOnError 是 ai 节点推理失败/越权/输出违约后的升级路由。
	TransitionReasonAIOnError = "ai_on_error"
)

func (k OccKind) String() string {
	names := [...]string{
		"started", "event_consumed", "event_released", "node_visited",
		"transition", "node_set", "status", "variable_set",
		"scope_pushed", "scope_popped", "branch_updated",
		"waiting_set", "waiting_cleared", "woke",
		"command_issued", "command_result", "compensation_pushed", "compensation_fired",
		"def_activated", "tool_blocked", "ai_blocked",
	}
	if int(k) >= 0 && int(k) < len(names) {
		return names[k]
	}
	return fmt.Sprintf("occ(%d)", int(k))
}

// Occurrence 是日志中的一笔不可变事实。载荷字段按 Kind 取用,JSON 序列化时
// 未用字段全部省略——一个宽结构换取可持久化与可读的审计流。
type Occurrence struct {
	Seq         int64     `json:"seq"`
	Time        time.Time `json:"time"`
	InstanceID  string    `json:"instanceId,omitempty"`
	ExecutionID string    `json:"executionId,omitempty"`
	Kind        OccKind   `json:"kind"`

	// OccEventConsumed / OccEventReleased
	Event *Event `json:"event,omitempty"`

	// 归属契约(M1/W3):事件消费、并行分支决策、时间轴自产迁移均可携带
	// 行为主体。Actor 是日志读者无需窥探载荷即可回答"谁做的"的审计字段;
	// 外部事件沿用 Event.Principal,引擎自产迁移使用 system principal。
	// 未要求归属的旧事件仍可为空,保持旧日志兼容。
	Actor *Principal `json:"actor,omitempty"`

	// OccStarted(仅 ID)/ OccNodeVisited / OccNodeSet / OccBranchUpdated
	// (NodeID 为 fork 节点)/ OccWaitingSet/Cleared/Woke(Slot)
	NodeID string `json:"nodeId,omitempty"`
	Slot   string `json:"slot,omitempty"`

	// OccTransition
	FromNode        string `json:"fromNode,omitempty"`
	ToNode          string `json:"toNode,omitempty"`
	TransitionEvent string `json:"transitionEvent,omitempty"`
	// TransitionReason 显式标记迁移的成因(M3 对比指标用):deadline 超时升级、
	// ai onError 升级等。字段纯增量,旧日志为空时按 TransitionEvent 兼容推断。
	TransitionReason string `json:"transitionReason,omitempty"`

	// OccStatus
	Status string `json:"status,omitempty"`

	// OccVariableSet
	VarKey   string      `json:"varKey,omitempty"`
	VarValue interface{} `json:"varValue,omitempty"`

	// OccBranchUpdated:分支整体快照(含 ArrivedJoin)
	Branch *BranchState `json:"branch,omitempty"`

	// OccWaitingSet:等待槽快照
	Waiting *WaitingState `json:"waiting,omitempty"`

	// OccScopePushed:压栈时刻的作用域快照(深拷贝)
	Scope *ParallelScope `json:"scope,omitempty"`

	ToolCharge *ToolCharge `json:"toolCharge,omitempty"`
	ToolName   string      `json:"toolName,omitempty"`
	// OccCommandIssued
	Command *SideEffectCommand `json:"command,omitempty"`

	// OccCommandResult
	CommandID string                 `json:"commandId,omitempty"`
	Result    string                 `json:"result,omitempty"`
	Outcome   map[string]interface{} `json:"outcome,omitempty"`
	ErrText   string                 `json:"errText,omitempty"`

	// OccCompensationPushed / OccCompensationFired
	Undo *UndoEntry `json:"undo,omitempty"`
	Key  string     `json:"key,omitempty"`

	// 定义级事实(M2):定义键与激活快照。与实例级字段互斥——定义账不写
	// InstanceID/ExecutionID,实例账不写 DefID/DefVersion(分账)。
	DefID      string           `json:"defId,omitempty"`
	DefVersion string           `json:"defVersion,omitempty"`
	Activation *ActivationState `json:"activation,omitempty"`
}

// Journal 是事实的追加落点(阶段 2 提供持久化实现;内核只依赖此接口)。
type Journal interface {
	// Append 追加一笔事实;实现方负责分配 Seq(单调递增)。
	// 由实例执行 goroutine 串行调用,实现需跨实例并发安全。
	Append(occ *Occurrence) error
}

// JournalProgress 是可选能力:按实例查询日志进度(最大序号)。Manager 的快照
// 机制用它决定"距上次快照又累积了多少事实"。持久化实现按需提供。
type JournalProgress interface {
	// MaxSeq 返回实例日志的最大序号;空日志返回 0。
	MaxSeq(instanceID string) (int64, error)
}

// MemoryJournal 是进程内的默认实现(测试与嵌入式场景)。
type MemoryJournal struct {
	mu     sync.Mutex
	occs   []Occurrence
	next   int64
	maxSeq map[string]int64 // 实例 → 其日志最大序号(JournalProgress 用)
}

func NewMemoryJournal() *MemoryJournal { return &MemoryJournal{maxSeq: map[string]int64{}} }

func (m *MemoryJournal) Append(occ *Occurrence) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.next++
	occ.Seq = m.next
	cp := cloneOccurrence(*occ)
	m.occs = append(m.occs, cp)
	if m.maxSeq == nil {
		m.maxSeq = map[string]int64{}
	}
	if occ.Seq > m.maxSeq[occ.InstanceID] {
		m.maxSeq[occ.InstanceID] = occ.Seq
	}
	return nil
}

// MaxSeq 返回实例日志的最大序号(空日志返回 0)。JournalProgress 实现。
func (m *MemoryJournal) MaxSeq(instanceID string) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.maxSeq[instanceID], nil
}

// Occurrences 返回日志的深拷贝(读取安全,修改返回值不会改写入账事实)。
func (m *MemoryJournal) Occurrences() []Occurrence {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneOccurrences(m.occs)
}

// LoadOccurrences 返回指定实例的事实(按 Seq 升序),实现 JournalReader。
func (m *MemoryJournal) LoadOccurrences(instanceID string) ([]Occurrence, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []Occurrence
	for _, occ := range m.occs {
		if occ.InstanceID == instanceID {
			out = append(out, cloneOccurrence(occ))
		}
	}
	return out, nil
}

// Len 返回当前事实条数。
func (m *MemoryJournal) Len() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.occs)
}

// foldContext 按日志重建上下文。apply 只改状态、不再记账(折叠上下文的
// Journal 恒为 nil),因此 fold(日志) 幂等且不产生二次事实。
func foldContext(def *ProcessDef, occs []Occurrence) (*ExecutionContext, error) {
	ctx := NewExecutionContext(def, "", "")
	if err := foldOnto(ctx, occs); err != nil {
		return nil, err
	}
	return ctx, nil
}

// foldOnto 把事实追加折叠到既有上下文上。全量折叠(foldContext)从空白上下文
// 出发;快照恢复路径则从 Savepoint 反序列化出的上下文出发,只重放增量事实。
func foldOnto(ctx *ExecutionContext, occs []Occurrence) error {
	for i := range occs {
		if err := applyOcc(ctx, &occs[i]); err != nil {
			return err
		}
	}
	return nil
}

// applyOcc 把一笔事实应用到上下文。只改状态、不记账。
func applyOcc(ctx *ExecutionContext, occ *Occurrence) error {
	switch occ.Kind {
	case OccStarted:
		ctx.InstanceID = occ.InstanceID
		ctx.ExecutionID = occ.ExecutionID
		// 精确复现开始时刻:旧测试曾用秒级容差掩盖"折叠后 StartedAt 变成
		// 恢复当时时间"的偏差,时间旅行/重放要求逐字段一致。
		if !occ.Time.IsZero() {
			ctx.StartedAt = occ.Time
		}
	case OccEventConsumed:
		if occ.Event != nil {
			if occ.Event.ID != "" {
				ctx.processedEvents[occ.Event.ID] = occ.Time.UnixNano()
			}
			// 领域事件(经 AcceptEvent 入账,带 Name)成为新的当前事件;纯幂等键
			// 消费(TryConsumeEvent,如 wake:slot:node:kind:visit,无 Name)只入去重表,
			// 不污染当前事件——否则 FoldTo 到 wake 幂等点会折出一个无 Name、无
			// 归属的幽灵事件,而 live 在该时刻的 CurrentEvent 是 nil/上一个领域事件。
			if occ.Event.Name != "" {
				ctx.CurrentEvent = occ.Event
			}
		}
	case OccEventReleased:
		if occ.Event != nil {
			delete(ctx.processedEvents, occ.Event.ID)
		}
	case OccNodeVisited:
		ctx.VisitCounts[occ.NodeID]++
	case OccTransition:
		ctx.CurrentNode = occ.ToNode
		applyStatus(ctx, StatusRunning, occ.Time)
	case OccNodeSet:
		ctx.CurrentNode = occ.NodeID
	case OccStatus:
		applyStatus(ctx, ParseExecutionStatus(occ.Status), occ.Time)
	case OccVariableSet:
		ctx.Variables[occ.VarKey] = occ.VarValue
	case OccScopePushed:
		if occ.Scope == nil {
			return fmt.Errorf("occ#%d: scope_pushed without snapshot", occ.Seq)
		}
		ctx.Scopes = append(ctx.Scopes, cloneScope(occ.Scope))
	case OccScopePopped:
		if n := len(ctx.Scopes); n > 0 {
			ctx.Scopes = ctx.Scopes[:n-1]
		}
	case OccBranchUpdated:
		if occ.Branch == nil {
			return fmt.Errorf("occ#%d: branch_updated without snapshot", occ.Seq)
		}
		scope := findScopeByFork(ctx, occ.NodeID)
		if scope == nil {
			return fmt.Errorf("occ#%d: branch %q references unknown scope %q", occ.Seq, occ.Branch.ID, occ.NodeID)
		}
		b, ok := scope.Branches[occ.Branch.ID]
		if !ok {
			return fmt.Errorf("occ#%d: unknown branch %q in scope %q", occ.Seq, occ.Branch.ID, occ.NodeID)
		}
		*b = *occ.Branch
		// branchReachedJoin 曾补填的汇合点由此恢复。
		if scope.JoinNode == "" && b.ArrivedJoin != "" {
			scope.JoinNode = b.ArrivedJoin
		}
	case OccWaitingSet:
		if occ.Waiting == nil {
			return fmt.Errorf("occ#%d: waiting_set without snapshot", occ.Seq)
		}
		w := *occ.Waiting
		ctx.Waitings[occ.Slot] = &w
	case OccWaitingCleared:
		delete(ctx.Waitings, occ.Slot)
	case OccWoke:
		ctx.CurrentEvent = nil
		delete(ctx.Waitings, occ.Slot)
	case OccCommandIssued:
		if occ.ToolCharge != nil {
			ctx.ToolCharges = append(ctx.ToolCharges, *occ.ToolCharge)
		}
	case OccToolBlocked, OccAIBlocked:
	// Audit only. The following transition records escalation.
	case OccDefActivated:
		// 定义级事实(M2):规则账,与实例账分账——不落实例上下文。
		// 激活史的折叠见 activation.go 的 foldActivation。
	case OccCommandResult:
		res := SideEffectResult{CommandID: occ.CommandID, Status: occ.Result, Outcome: occ.Outcome}
		if occ.ErrText != "" {
			res.Error = errors.New(occ.ErrText)
		}
		ctx.SideEffectResults = append(ctx.SideEffectResults, res)
	case OccCompensationPushed:
		if occ.Undo != nil {
			e := *occ.Undo
			ctx.UndoStack = append(ctx.UndoStack, e)
		}
	case OccCompensationFired:
		for j := range ctx.UndoStack {
			if ctx.UndoStack[j].Key == occ.Key {
				ctx.UndoStack[j].Done = true
			}
		}
	default:
		return fmt.Errorf("occ#%d: unknown kind %s", occ.Seq, occ.Kind)
	}
	return nil
}

// occurrencesAfter 返回 seq 大于 after 的事实(快照恢复后的增量重放)。
// LoadOccurrences 契约保证按 Seq 升序,因此可线性扫描。
func occurrencesAfter(occs []Occurrence, after int64) []Occurrence {
	for i := range occs {
		if occs[i].Seq > after {
			return occs[i:]
		}
	}
	return nil
}

// applyStatus 折叠路径的 setStatus(不记账、以事实时间为准)。
func applyStatus(ctx *ExecutionContext, s ExecutionStatus, at time.Time) {
	ctx.Status = s
	ctx.UpdatedAt = at
	if isTerminalStatus(s) {
		ctx.CompletedAt = at
	}
}

func findScopeByFork(ctx *ExecutionContext, forkNode string) *ParallelScope {
	for _, s := range ctx.Scopes {
		if s.ForkNode == forkNode {
			return s
		}
	}
	return nil
}

// cloneScope 深拷贝作用域(事实快照与折叠重建共用)。
func cloneScope(s *ParallelScope) *ParallelScope {
	if s == nil {
		return nil
	}
	cp := *s
	if s.Branches != nil {
		cp.Branches = make(map[string]*BranchState, len(s.Branches))
		for id, b := range s.Branches {
			bcp := *b
			bcp.Actor = b.Actor.clone()
			cp.Branches[id] = &bcp
		}
	}
	return &cp
}

// Fold 从日志重建实例的当前状态。结果上下文未绑定 Journal(只读视图);
// 若要继续执行,使用 Resume。
func Fold(def *ProcessDef, occs []Occurrence) (*ExecutionContext, error) {
	return foldContext(def, occs)
}

// FoldTo 重建日志前 upto 条(含)事实时刻的状态——时间旅行。
func FoldTo(def *ProcessDef, occs []Occurrence, upto int64) (*ExecutionContext, error) {
	for i := range occs {
		if occs[i].Seq > upto {
			return foldContext(def, occs[:i])
		}
	}
	return foldContext(def, occs)
}

// Resume 把日志折叠为可继续执行的上下文并绑定 Runtime。宿主通过
// WithJournal 提供续写用的 Journal(幂等表/undo 栈/等待槽均已随日志恢复,
// 恢复后同一事件重放仍被拒绝、同一命令重放仍被去重)。
func Resume(def *ProcessDef, occs []Occurrence, sideEffects SideEffectExecutor, opts ...RuntimeOption) (*Runtime, error) {
	ctx, err := Fold(def, occs)
	if err != nil {
		return nil, err
	}
	all := append([]RuntimeOption{WithExecutionContext(ctx)}, opts...)
	return NewRuntime(def, sideEffects, all...), nil
}

// PendingCommands 返回"已派发但未 resolved"的命令——日志的 outbox 视图。
// 宿主的 worker 恢复时据此重投递;命令幂等键保证重投递安全。
func PendingCommands(occs []Occurrence) []SideEffectCommand {
	pending := map[string]*SideEffectCommand{}
	var order []string
	for i := range occs {
		switch occs[i].Kind {
		case OccCommandIssued:
			if occs[i].Command != nil {
				if _, seen := pending[occs[i].Command.ID]; !seen {
					order = append(order, occs[i].Command.ID)
				}
				cp := *occs[i].Command
				pending[cp.ID] = &cp
			}
		case OccCommandResult:
			delete(pending, occs[i].CommandID)
		}
	}
	out := make([]SideEffectCommand, 0, len(pending))
	for _, id := range order {
		if cmd, ok := pending[id]; ok {
			out = append(out, *cmd)
		}
	}
	return out
}

// FailedCommand 是一笔最终失败(最近一次结果为 failed)的副作用命令。
type FailedCommand struct {
	Command SideEffectCommand
	Status  string
	ErrText string
}

// FailedCommands 返回日志的死信视图:已派发且最近一次结果为 failed 的命令。
// 它们不会被 outbox 重投递(PendingCommands 只含未 resolved 的),但失败原因
// 必须可见——宿主据此告警、人工介入或对账,而不是让静默失败溜走。
func FailedCommands(occs []Occurrence) []FailedCommand {
	type slot struct {
		cmd     *SideEffectCommand
		status  string
		errText string
	}
	issued := map[string]*slot{}
	var order []string
	for i := range occs {
		switch occs[i].Kind {
		case OccCommandIssued:
			if occs[i].Command == nil {
				continue
			}
			if _, seen := issued[occs[i].Command.ID]; !seen {
				order = append(order, occs[i].Command.ID)
			}
			cp := *occs[i].Command
			// 同一命令可能多次派发(重试),保留最后一次派发的载荷。
			issued[cp.ID] = &slot{cmd: &cp}
		case OccCommandResult:
			if s := issued[occs[i].CommandID]; s != nil {
				s.status = occs[i].Result
				s.errText = occs[i].ErrText
			}
		}
	}
	var out []FailedCommand
	for _, id := range order {
		if s := issued[id]; s != nil && s.status == "failed" {
			out = append(out, FailedCommand{Command: *s.cmd, Status: s.status, ErrText: s.errText})
		}
	}
	return out
}

// marshalOccs 供测试与调试:把日志序列化为 JSON(审计留档格式)。
func marshalOccs(occs []Occurrence) ([]byte, error) {
	return json.Marshal(occs)
}
