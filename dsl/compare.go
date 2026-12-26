package dsl

import (
	"encoding/json"
	"fmt"
)

// compare.go — M3a(W6):同一定义两次执行的运行对比 v1。
//
// 工具预算按节点独立统计。模型推理次数以"被接受的模型决策数"为代理指标:统计
// OccEventConsumed 且 Actor.Kind=model 的事实,而不是 AI 命令派发次数,避免
// outbox 重试把一次推理重复计费。升级率的分母是被接受的领域事件决策数;
// 升级只认显式迁移成因(Occurrence/BranchState 的 TransitionReason),
// deadline 迁移与 AI onError 升级在线性与并行分支上同口径统计。

// ToolMetrics counts issued reservations and rejections for one AI node.
type ToolMetrics struct {
	Calls   int   `json:"calls"`
	Amount  int64 `json:"amount"`
	Blocked int   `json:"blocked"`
}

// RunMetrics 是一次执行的可比较指标集。
type RunMetrics struct {
	Tools map[string]ToolMetrics `json:"tools,omitempty"`

	InstanceID     string   `json:"instanceId"`
	ExecutionID    string   `json:"executionId"`
	Status         string   `json:"status"`
	Routes         []string `json:"routes"`
	Decisions      int      `json:"decisions"`
	Escalations    int      `json:"escalations"`
	EscalationRate float64  `json:"escalationRate"`
	ModelCalls     int      `json:"modelCalls"`
}

// RunComparison 是两次执行的指标与差值。RoutingAgreement 按路由序列相同位置
// 的一致比例计算,分母为较长序列;SameRoutes 要求长度与每一步都一致。
type RunComparison struct {
	A                   RunMetrics `json:"a"`
	B                   RunMetrics `json:"b"`
	SameRoutes          bool       `json:"sameRoutes"`
	RoutingAgreement    float64    `json:"routingAgreement"`
	EscalationRateDelta float64    `json:"escalationRateDelta"`
	ModelCallDelta      int        `json:"modelCallDelta"`
}

// CompareRuns 比较同一定义的两次实例日志。def 用于识别 AI onError 升级路由;
// 日志本身尚未记录定义 hash,调用方须保证两组日志确由该定义产生。
func CompareRuns(def *ProcessDef, a, b []Occurrence) (*RunComparison, error) {
	if def == nil {
		return nil, fmt.Errorf("compare runs: nil definition")
	}
	ma, err := metricsForRun(def, a)
	if err != nil {
		return nil, fmt.Errorf("compare run A: %w", err)
	}
	mb, err := metricsForRun(def, b)
	if err != nil {
		return nil, fmt.Errorf("compare run B: %w", err)
	}

	agreement := 1.0
	if len(ma.Routes) != 0 || len(mb.Routes) != 0 {
		longer := len(ma.Routes)
		if len(mb.Routes) > longer {
			longer = len(mb.Routes)
		}
		shorter := len(ma.Routes)
		if len(mb.Routes) < shorter {
			shorter = len(mb.Routes)
		}
		matched := 0
		for i := 0; i < shorter; i++ {
			if ma.Routes[i] == mb.Routes[i] {
				matched++
			}
		}
		agreement = float64(matched) / float64(longer)
	}
	return &RunComparison{
		A:                   ma,
		B:                   mb,
		SameRoutes:          len(ma.Routes) == len(mb.Routes) && agreement == 1,
		RoutingAgreement:    agreement,
		EscalationRateDelta: ma.EscalationRate - mb.EscalationRate,
		ModelCallDelta:      ma.ModelCalls - mb.ModelCalls,
	}, nil
}

// routeSegment 是路由序列的结构化编码(JSON 字符串)。节点 ID/事件名可包含
// "->" 等分隔符,简单字符串拼接会让不同路由比较为相同;结构化编码保证
// Routes 的每个元素无歧义。
type routeSegment struct {
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Event  string `json:"event,omitempty"`
	Branch string `json:"branch,omitempty"`
	Reason string `json:"reason,omitempty"`
}

func (s routeSegment) encode() string {
	b, err := json.Marshal(s)
	if err != nil {
		// routeSegment 只含字符串字段,Marshal 不可能失败;防御性兜底。
		return fmt.Sprintf("%+v", s)
	}
	return string(b)
}

func metricsForRun(def *ProcessDef, occs []Occurrence) (RunMetrics, error) {
	if len(occs) == 0 {
		return RunMetrics{}, fmt.Errorf("empty execution log")
	}
	m := RunMetrics{Status: StatusPending.String()}
	branchNodes := map[string]string{}
	for i := range occs {
		occ := &occs[i]
		if occ.InstanceID == "" {
			return RunMetrics{}, fmt.Errorf("occ#%d has no instance id", occ.Seq)
		}
		if m.InstanceID == "" {
			m.InstanceID = occ.InstanceID
			m.ExecutionID = occ.ExecutionID
		} else if occ.InstanceID != m.InstanceID || occ.ExecutionID != m.ExecutionID {
			return RunMetrics{}, fmt.Errorf("occ#%d mixes executions %s/%s and %s/%s",
				occ.Seq, m.InstanceID, m.ExecutionID, occ.InstanceID, occ.ExecutionID)
		}

		switch occ.Kind {
		case OccToolBlocked, OccCommandIssued:
			if (occ.Kind == OccCommandIssued && occ.ToolCharge == nil) || (occ.Kind == OccToolBlocked && occ.NodeID == "") {
				continue
			}
			if m.Tools == nil {
				m.Tools = map[string]ToolMetrics{}
			}
			node := occ.NodeID
			if occ.ToolCharge != nil {
				node = occ.ToolCharge.NodeID
			}
			tm := m.Tools[node]
			if occ.Kind == OccToolBlocked {
				tm.Blocked++
			} else {
				tm.Calls++
				tm.Amount += occ.ToolCharge.Amount
			}
			m.Tools[node] = tm
		case OccEventConsumed:
			if occ.Event != nil && occ.Event.Name != "" {
				m.Decisions++
			}
			if occ.Actor != nil && occ.Actor.Kind == PrincipalModel {
				m.ModelCalls++
			}
		case OccTransition:
			m.Routes = append(m.Routes, routeSegment{
				From: occ.FromNode, To: occ.ToNode,
				Event: occ.TransitionEvent, Reason: occ.TransitionReason,
			}.encode())
			if isEscalationReason(occ.TransitionReason, occ.TransitionEvent) {
				m.Escalations++
			}
		case OccScopePushed:
			// 环路流程再次进入同一 fork:分支 ID 会复用,必须以新作用域重置
			// 分支跟踪,否则第二轮路由会接在上一轮的终点之后。
			if occ.Scope != nil {
				for id := range occ.Scope.Branches {
					delete(branchNodes, id)
				}
			}
		case OccBranchUpdated:
			if occ.Branch == nil {
				continue
			}
			id := occ.Branch.ID
			previous, seen := branchNodes[id]
			if !seen && occ.Branch.StartNode != "" {
				m.Routes = append(m.Routes, routeSegment{
					From: occ.NodeID, To: occ.Branch.StartNode, Branch: id,
				}.encode())
				previous = occ.Branch.StartNode
			}
			if current := occ.Branch.CurrentNode; current != "" && current != previous {
				m.Routes = append(m.Routes, routeSegment{
					From: previous, To: current, Branch: id, Reason: occ.Branch.TransitionReason,
				}.encode())
			}
			if isEscalationReason(occ.Branch.TransitionReason, "") {
				m.Escalations++
			}
			branchNodes[id] = occ.Branch.CurrentNode
		case OccStatus:
			m.Status = occ.Status
		}
	}
	if m.Decisions > 0 {
		m.EscalationRate = float64(m.Escalations) / float64(m.Decisions)
	}
	return m, nil
}

// isEscalationReason 只信显式迁移成因;TransitionEvent == "deadline" 是
// 无 reason 字段的旧日志兼容路径。AI onError 升级不再从 from/to 推断——
// 正常路由可能恰好指向 onError 目标。
func isEscalationReason(reason, event string) bool {
	switch reason {
	case TransitionReasonDeadline, TransitionReasonAIOnError:
		return true
	}
	return event == TransitionReasonDeadline
}
