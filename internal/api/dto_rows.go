package api

import (
	"personal-ai-workspace/internal/domain"
	"personal-ai-workspace/internal/storage"
	"personal-ai-workspace/internal/task"
)

// Row adapters: the modules still return storage rows. Each row converts to its domain
// type (same fields), then maps to its DTO. An adapter goes away when its module returns
// domain types.

func taskRowDTO(t storage.Task) taskDTO { return toTaskDTO(domain.Task(t)) }

func taskRowsDTO(ts []storage.Task) []taskDTO { return mapAll(ts, taskRowDTO) }

func taskResultRowDTO(r task.TaskResult) taskResultDTO {
	return taskResultDTO{taskDTO: taskRowDTO(r.Task), Worktree: r.Worktree}
}

func repositoryRowDTO(r storage.Repository) repositoryDTO {
	return toRepositoryDTO(domain.Repository(r))
}

func sessionRowsDTO(ss []storage.AgentSession) []agentSessionDTO {
	return mapAll(ss, func(s storage.AgentSession) agentSessionDTO { return toAgentSessionDTO(domain.AgentSession(s)) })
}

func sessionStatusRowDTO(s task.SessionStatus) sessionStatusDTO {
	return sessionStatusDTO{agentSessionDTO: toAgentSessionDTO(domain.AgentSession(s.AgentSession)),
		Alive: s.Alive, Exists: s.Exists, Attached: s.Attached, AttachCommand: s.AttachCommand}
}

func eventRowDTO(e storage.Event) eventDTO { return toEventDTO(domain.Event(e)) }

func eventRowsDTO(es []storage.Event) []eventDTO { return mapAll(es, eventRowDTO) }

func notificationRowDTO(n storage.Notification) notificationDTO {
	return toNotificationDTO(domain.Notification(n))
}

func notificationRowsDTO(ns []storage.Notification) []notificationDTO {
	return mapAll(ns, notificationRowDTO)
}

func approvalRowDTO(a storage.ApprovalRequest) approvalDTO {
	return toApprovalDTO(domain.ApprovalRequest(a))
}

func approvalRowsDTO(as []storage.ApprovalRequest) []approvalDTO { return mapAll(as, approvalRowDTO) }

func usageRowsDTO(us []storage.AgentUsage) []agentUsageDTO {
	return mapAll(us, func(u storage.AgentUsage) agentUsageDTO { return toAgentUsageDTO(domain.AgentUsage(u)) })
}

func hostMetricRowsDTO(ms []storage.HostMetric) []hostMetricDTO {
	return mapAll(ms, func(m storage.HostMetric) hostMetricDTO { return toHostMetricDTO(domain.HostMetric(m)) })
}

func commandHistoryRowsDTO(hs []storage.CommandHistory) []commandHistoryDTO {
	return mapAll(hs, func(h storage.CommandHistory) commandHistoryDTO { return toCommandHistoryDTO(domain.CommandHistory(h)) })
}

func auditRowsDTO(ls []storage.AuditLog) []auditLogDTO {
	return mapAll(ls, func(l storage.AuditLog) auditLogDTO { return toAuditLogDTO(domain.AuditLog(l)) })
}
