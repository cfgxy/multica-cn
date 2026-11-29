/**
 * Mobile Task Execution Ledger component (RUYI-971).
 * Displays structured Acceptance Criteria (AC) and dynamic TODOs directly
 * in the mobile issue detail view, providing real-time visibility into
 * agent execution progress, verification status, next steps, and blockers.
 */
import { useState } from "react";
import { View, Pressable } from "react-native";
import { Ionicons } from "@expo/vector-icons";
import { useQuery } from "@tanstack/react-query";
import type {
  IssueACStatus,
  IssueTodoStatus,
  IssueAcceptanceCriteria,
  IssueTodo,
} from "@multica/core/types";
import { Text } from "@/components/ui/text";
import { Card } from "@/components/ui/card";
import { issueLedgerOptions } from "@/data/queries/issues";
import { useWorkspaceStore } from "@/data/workspace-store";
import { useT } from "@/lib/use-t";
import { cn } from "@/lib/utils";

export interface IssueTaskLedgerProps {
  issueId: string;
}

export function IssueTaskLedger({ issueId }: IssueTaskLedgerProps) {
  const { t } = useT("issues");
  const wsId = useWorkspaceStore((s) => s.currentWorkspaceId);
  const { data: ledger, isLoading } = useQuery(
    issueLedgerOptions(wsId, issueId),
  );

  const [isExpanded, setIsExpanded] = useState(true);

  if (isLoading && !ledger) {
    return (
      <View className="px-4 pb-4">
        <Card className="p-3 bg-muted/20 border-border animate-pulse">
          <View className="h-4 w-40 bg-muted/60 rounded mb-2" />
          <View className="h-3 w-56 bg-muted/40 rounded" />
        </Card>
      </View>
    );
  }

  const acs = ledger?.acs ?? [];
  const todos = ledger?.todos ?? [];
  const summary = ledger?.summary;

  // If there are no ACs and no TODOs, hide the ledger block to prevent clutter
  if (acs.length === 0 && todos.length === 0) {
    return null;
  }

  const renderACStatusBadge = (status: IssueACStatus) => {
    switch (status) {
      case "verified":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-emerald-500/15 border border-emerald-500/30 px-2 py-0.5">
            <Ionicons name="checkmark-circle" size={12} color="#10b981" />
            <Text className="text-[11px] font-medium text-emerald-600 dark:text-emerald-400">
              {t("ledger.status_verified", "Verified")}
            </Text>
          </View>
        );
      case "pending_verification":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-amber-500/15 border border-amber-500/30 px-2 py-0.5">
            <Ionicons name="time" size={12} color="#f59e0b" />
            <Text className="text-[11px] font-medium text-amber-600 dark:text-amber-400">
              {t("ledger.status_pending_verification", "Pending Verification")}
            </Text>
          </View>
        );
      case "rejected":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-rose-500/15 border border-rose-500/30 px-2 py-0.5">
            <Ionicons name="close-circle" size={12} color="#f43f5e" />
            <Text className="text-[11px] font-medium text-rose-600 dark:text-rose-400">
              {t("ledger.status_rejected", "Rejected")}
            </Text>
          </View>
        );
      case "uncompleted":
      default:
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-muted border border-border px-2 py-0.5">
            <Ionicons name="ellipse-outline" size={10} color="#888888" />
            <Text className="text-[11px] font-medium text-muted-foreground">
              {t("ledger.status_uncompleted", "Uncompleted")}
            </Text>
          </View>
        );
    }
  };

  const renderTodoStatusBadge = (status: IssueTodoStatus) => {
    switch (status) {
      case "completed":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-emerald-500/15 border border-emerald-500/30 px-2 py-0.5">
            <Ionicons name="checkmark-circle" size={12} color="#10b981" />
            <Text className="text-[11px] font-medium text-emerald-600 dark:text-emerald-400">
              {t("ledger.status_completed", "Completed")}
            </Text>
          </View>
        );
      case "in_progress":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-blue-500/15 border border-blue-500/30 px-2 py-0.5">
            <Ionicons name="play" size={11} color="#3b82f6" />
            <Text className="text-[11px] font-medium text-blue-600 dark:text-blue-400">
              {t("ledger.status_in_progress", "In Progress")}
            </Text>
          </View>
        );
      case "blocked":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-rose-500/15 border border-rose-500/30 px-2 py-0.5">
            <Ionicons name="alert-circle" size={12} color="#f43f5e" />
            <Text className="text-[11px] font-medium text-rose-600 dark:text-rose-400">
              {t("ledger.status_blocked", "Blocked")}
            </Text>
          </View>
        );
      case "pending_verification":
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-purple-500/15 border border-purple-500/30 px-2 py-0.5">
            <Ionicons name="shield-checkmark" size={11} color="#a855f7" />
            <Text className="text-[11px] font-medium text-purple-600 dark:text-purple-400">
              {t("ledger.status_pending_verification", "Pending Verification")}
            </Text>
          </View>
        );
      case "pending":
      default:
        return (
          <View className="flex-row items-center gap-1 rounded-full bg-muted border border-border px-2 py-0.5">
            <Ionicons name="radio-button-off" size={10} color="#888888" />
            <Text className="text-[11px] font-medium text-muted-foreground">
              {t("ledger.status_pending", "Pending")}
            </Text>
          </View>
        );
    }
  };

  const hasBlocked = (summary?.todo_blocked ?? 0) > 0;
  const blockedTodos = todos.filter((td) => td.status === "blocked");

  return (
    <View className="px-4 pb-4">
      <Card className="overflow-hidden border border-border/80 bg-card/60 p-0 shadow-sm">
        {/* Header bar */}
        <Pressable
          onPress={() => setIsExpanded((prev) => !prev)}
          className="flex-row items-center justify-between p-3.5 bg-secondary/30 active:bg-secondary/50"
        >
          <View className="flex-row items-center gap-2">
            <Ionicons name="list-circle" size={20} color="#3b82f6" />
            <Text className="text-sm font-semibold text-foreground">
              {t("ledger.title", "Task State Ledger")}
            </Text>
            {/* Summary counters */}
            <View className="flex-row items-center gap-1.5 ml-1">
              {summary && summary.ac_total > 0 && (
                <View className="rounded bg-secondary px-1.5 py-0.5 border border-border">
                  <Text className="text-[10px] font-medium text-muted-foreground">
                    AC {summary.ac_verified}/{summary.ac_total}
                  </Text>
                </View>
              )}
              {summary && summary.todo_total > 0 && (
                <View className="rounded bg-secondary px-1.5 py-0.5 border border-border">
                  <Text className="text-[10px] font-medium text-muted-foreground">
                    {t("status.todo", "Todo")} {summary.todo_completed}/{summary.todo_total}
                  </Text>
                </View>
              )}
            </View>
          </View>

          <View className="flex-row items-center gap-1.5">
            {hasBlocked && (
              <View className="flex-row items-center gap-1 rounded-full bg-rose-500/20 px-2 py-0.5 border border-rose-500/30">
                <Ionicons name="alert-circle" size={12} color="#f43f5e" />
                <Text className="text-[10px] font-semibold text-rose-600 dark:text-rose-400">
                  {summary?.todo_blocked} 阻塞
                </Text>
              </View>
            )}
            <Ionicons
              name={isExpanded ? "chevron-up" : "chevron-down"}
              size={16}
              color="#888888"
            />
          </View>
        </Pressable>

        {/* Content body */}
        {isExpanded && (
          <View className="p-3.5 gap-3.5">
            {/* Blocker Alert Banner */}
            {hasBlocked && (
              <View className="rounded-lg border border-rose-500/30 bg-rose-500/10 p-2.5 gap-1.5">
                <View className="flex-row items-center gap-1.5">
                  <Ionicons name="warning" size={14} color="#f43f5e" />
                  <Text className="text-xs font-semibold text-rose-600 dark:text-rose-400">
                    存在阻断执行项
                  </Text>
                </View>
                {blockedTodos.map((td) => (
                  <View key={td.id} className="pl-4">
                    <Text className="text-xs text-rose-700 dark:text-rose-300">
                      • {td.title}: {td.blocked_reason || "未填写具体阻塞原因"}
                    </Text>
                  </View>
                ))}
              </View>
            )}

            {/* Current Next Steps Banner */}
            {summary?.current_next_steps && summary.current_next_steps.length > 0 && (
              <View className="rounded-lg border border-blue-500/25 bg-blue-500/5 p-2.5 gap-1">
                <View className="flex-row items-center gap-1.5">
                  <Ionicons name="arrow-forward-circle" size={14} color="#3b82f6" />
                  <Text className="text-xs font-semibold text-blue-600 dark:text-blue-400">
                    当前执行下一步
                  </Text>
                </View>
                {summary.current_next_steps.slice(0, 3).map((step, idx) => (
                  <Text
                    key={idx}
                    className="text-xs text-muted-foreground pl-4"
                    numberOfLines={2}
                  >
                    • {step}
                  </Text>
                ))}
              </View>
            )}

            {/* Acceptance Criteria (AC) Section */}
            {acs.length > 0 && (
              <View className="gap-2">
                <View className="flex-row items-center justify-between">
                  <Text className="text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                    {t("ledger.ac_section", "Acceptance Criteria")} ({acs.length})
                  </Text>
                </View>

                <View className="gap-2">
                  {acs.map((ac: IssueAcceptanceCriteria) => (
                    <View
                      key={ac.id}
                      className={cn(
                        "rounded-lg border p-2.5 gap-1.5 bg-background/50",
                        ac.status === "verified"
                          ? "border-emerald-500/30 bg-emerald-500/5"
                          : ac.status === "rejected"
                            ? "border-rose-500/30 bg-rose-500/5"
                            : "border-border/70",
                      )}
                    >
                      <View className="flex-row items-start justify-between gap-2">
                        <View className="flex-1 flex-row items-center gap-1.5 flex-wrap">
                          <View className="rounded bg-secondary/80 px-1.5 py-0.5 border border-border">
                            <Text className="text-[10px] font-mono font-bold text-foreground">
                              {ac.key}
                            </Text>
                          </View>
                          <Text className="text-xs font-medium text-foreground flex-1">
                            {ac.title}
                          </Text>
                        </View>
                        {renderACStatusBadge(ac.status)}
                      </View>

                      {/* Rejection reason callout */}
                      {ac.status === "rejected" && ac.rejection_reason && (
                        <View className="rounded bg-rose-500/15 border border-rose-500/25 p-2">
                          <Text className="text-[11px] text-rose-600 dark:text-rose-400">
                            {t("ledger.reject_action", "Reject")}: {ac.rejection_reason}
                          </Text>
                        </View>
                      )}

                      {/* Evidence notes if available */}
                      {ac.evidence && ac.evidence.length > 0 && (
                        <View className="flex-row items-center gap-1 pl-0.5 pt-0.5">
                          <Ionicons name="document-text-outline" size={11} color="#888888" />
                          <Text className="text-[10px] text-muted-foreground">
                            {ac.evidence.length} {t("ledger.evidence", "Evidence")}
                          </Text>
                        </View>
                      )}
                    </View>
                  ))}
                </View>
              </View>
            )}

            {/* Dynamic TODOs Section */}
            {todos.length > 0 && (
              <View className="gap-2">
                <View className="flex-row items-center justify-between">
                  <Text className="text-xs font-semibold text-muted-foreground uppercase tracking-wider">
                    {t("ledger.todo_section", "Dynamic Execution TODOs")} ({todos.length})
                  </Text>
                </View>

                <View className="gap-2">
                  {todos.map((todo: IssueTodo) => (
                    <View
                      key={todo.id}
                      className={cn(
                        "rounded-lg border p-2.5 gap-1.5 bg-background/50",
                        todo.status === "completed"
                          ? "border-emerald-500/25 bg-emerald-500/5"
                          : todo.status === "blocked"
                            ? "border-rose-500/30 bg-rose-500/5"
                            : todo.status === "in_progress"
                              ? "border-blue-500/30 bg-blue-500/5"
                              : "border-border/70",
                      )}
                    >
                      <View className="flex-row items-start justify-between gap-2">
                        <Text className="text-xs font-medium text-foreground flex-1">
                          {todo.title}
                        </Text>
                        {renderTodoStatusBadge(todo.status)}
                      </View>

                      {/* Associated AC tags */}
                      {todo.ac_ids && todo.ac_ids.length > 0 && (
                        <View className="flex-row items-center gap-1 flex-wrap">
                          {todo.ac_ids.map((acIdOrKey) => (
                            <View
                              key={acIdOrKey}
                              className="rounded bg-secondary/80 px-1 py-0.2 border border-border"
                            >
                              <Text className="text-[9px] font-mono text-muted-foreground">
                                {acIdOrKey}
                              </Text>
                            </View>
                          ))}
                        </View>
                      )}

                      {/* Next step notice */}
                      {todo.next_step ? (
                        <View className="flex-row items-center gap-1 pt-0.5">
                          <Ionicons name="return-down-forward" size={11} color="#3b82f6" />
                          <Text className="text-[11px] text-blue-600 dark:text-blue-400 flex-1">
                            {t("ledger.next_step", "Next Step")}: {todo.next_step}
                          </Text>
                        </View>
                      ) : null}

                      {/* Blocked reason */}
                      {todo.status === "blocked" && todo.blocked_reason ? (
                        <View className="flex-row items-center gap-1 pt-0.5">
                          <Ionicons name="close-circle" size={11} color="#f43f5e" />
                          <Text className="text-[11px] text-rose-600 dark:text-rose-400 flex-1">
                            {t("ledger.blocked_reason", "Blocked Reason")}: {todo.blocked_reason}
                          </Text>
                        </View>
                      ) : null}
                    </View>
                  ))}
                </View>
              </View>
            )}
          </View>
        )}
      </Card>
    </View>
  );
}
