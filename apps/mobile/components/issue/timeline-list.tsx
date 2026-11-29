/**
 * The scrolling timeline. ASC chronological — oldest at top, newest near the
 * bottom (above the composer). Pull-to-refresh refetches issue + timeline.
 *
 * Backend returns the full timeline in one shot (server-side pagination
 * was dropped in #2322 — p99 ~30 entries per issue, cursor walking only
 * created bugs at reply-thread boundaries). The previous "Pull to load
 * older" UX and top-edge `fetchOlder` trigger are gone.
 *
 * Inbox deep-link — FlashList v2 `startRenderingFromBottom` (mirrors
 * chat-message-list.tsx):
 *   When `highlightCommentId` is set, we pass
 *   `maintainVisibleContentPosition.startRenderingFromBottom: true` to
 *   FlashList and remount the list via `key={`hl-${highlightNonce}`}` once
 *   timeline data has arrived. FlashList's `getInitialScrollIndex()` then
 *   lands on the last data item; after the initial paint MVCP keeps the
 *   visible content stable across async resizes (Shiki highlight, image
 *   natural-size, WS `comment:updated`). No JS-side scroll dance.
 *
 *   The previous implementation hand-rolled a `landed` state gate that
 *   re-fired `scrollToEnd` on every `onContentSizeChange`. That deadlocked
 *   the user at the bottom: `onScrollBeginDrag` queued `setLanded(true)`
 *   but a concurrent `onContentSizeChange` (from MVCP's own ScrollAnchor
 *   reposition, or from a markdown pass finishing) read the stale React
 *   closure, saw `landed === false`, and slammed the user back to bottom
 *   before the commit landed. State-vs-event races don't survive iOS
 *   markdown rendering hogging the JS thread.
 *
 *   The matching <CommentCard>'s `RootHighlightOverlay` fires when the
 *   target row enters the render window — so for a deep-link pointing
 *   at an old comment, the user scrolls up and the flash plays as the
 *   row mounts. `HIGHLIGHT_HOLD_MS` is the window for that.
 *
 *   Why not `scrollToIndex`: it requires accurate height estimates that
 *   variable-height markdown bubbles can't provide, even with
 *   `onScrollToIndexFailed` retry. Same lesson web learned (see
 *   `packages/views/issues/components/issue-detail.tsx:1822-1850` — they
 *   split the path into virtualized-for-browse / flat-for-deep-link
 *   precisely because "virtualization and 'land precisely on a target'
 *   have fundamentally opposed contracts"). Mobile sidesteps the split
 *   by not pretending to land precisely.
 *
 * `maintainVisibleContentPosition` is enabled by default on FlashList v2
 * and is implemented inside the C++ shadow tree — it compensates the
 * scroll offset both when a row is INSERTED above the viewport AND when
 * an upper row RESIZES (a WS `comment:updated` / `reaction:added` /
 * `resolved` event on an older comment used to push the user's read
 * position down by the delta). On FlatList the same prop was iOS-only
 * + JS-side; the FlashList path is steadier and animates the offset
 * compensation rather than snapping it.
 *
 * List engine: FlashList v2 (Shopify). Migrated from FlatList because:
 *   1. Cell recycling — markdown bubbles (Shiki highlight, image natural-
 *      size, lightbox provider injection) are expensive to mount; FlashList
 *      keeps them in recycled cells when scrolling through history rather
 *      than re-running the multi-pass render each time a row re-enters the
 *      window.
 *   2. Native MVCP — see paragraph above. Smoother behavior than FlatList's
 *      JS-side implementation when WS events resize an upper row.
 *   3. Async-render stability — async markdown size changes inside the
 *      viewport no longer cause the visual "twitch" we saw with FlatList,
 *      because FlashList re-layouts inside the shadow tree without
 *      surfacing a JS-side onContentSizeChange storm.
 *
 * What FlashList v2 does NOT change about this file:
 *   - The deep-link "land at bottom + flash on row mount" pattern (Linear
 *     iOS). FlashList's `scrollToIndex` is still estimate-based, so we
 *     intentionally don't try to land precisely on a specific comment —
 *     we land at the bottom and let `RootHighlightOverlay` claim the
 *     target when the user scrolls past it. `startRenderingFromBottom`
 *     is NOT enabled: a normal issue-open should show the header (title,
 *     description, status) first, not jump straight to the latest reply.
 *   - Spacing between rows. FlashList ignores `gap-*` on
 *     `contentContainer` the same way it does in chat-message-list.tsx —
 *     we use `ItemSeparatorComponent` for the 12 px breathing room and
 *     `ListHeaderComponentStyle` to add the same gap below the header.
 */
import {
  forwardRef,
  useCallback,
  useEffect,
  useImperativeHandle,
  useId,
  useMemo,
  useRef,
  useState,
} from "react";
import {
  ActivityIndicator,
  Platform,
  Pressable,
  RefreshControl,
  View,
  type LayoutChangeEvent,
  type NativeScrollEvent,
  type NativeSyntheticEvent,
  type ViewToken,
} from "react-native";
import { FlashList, type FlashListRef } from "@shopify/flash-list";
import { Ionicons } from "@expo/vector-icons";
import * as Haptics from "expo-haptics";
import { useQuery } from "@tanstack/react-query";
import type { Issue, TimelineEntry } from "@multica/core/types";
import type { TimelineSortMode } from "@multica/core/issues/timeline-sort";
import type { TimelineTruncationKind } from "@multica/core/issues/timeline-query";
import { COMMENT_HIGHLIGHT_TOTAL_MS } from "@multica/core/issues/comment-highlight";
import { Text } from "@/components/ui/text";
import { Tabs, TabsList, TabsTrigger } from "@/components/ui/tabs";
import { IssueHeaderCard } from "./issue-header-card";
import { IssueDescription } from "./issue-description";
import { IssueTaskLedger } from "./issue-task-ledger";
import { IssueReactionRow } from "./issue-reaction-row";
import { ActivityRow } from "./activity-row";
import { CommentCard } from "./comment-card";
import {
  clearIssueCommentBodyVisibility,
  clearIssueReferenceTailVisibility,
  hasPotentialIssueReference,
  replaceIssueCommentBodyVisibleIds,
  replaceIssueReferenceTailVisibleIds,
} from "@/lib/issue-reference-visibility";
import { useLastViewedStore } from "@/data/stores/last-viewed-store";
import {
  buildTimelineRowsModel,
  type TimelineRow,
} from "@/lib/timeline-thread";
import {
  interleaveDecisions,
  type TimelineListItem,
  DECISION_BATCH_BAR_ID,
} from "@/lib/timeline-decisions";
import {
  interleavePullRequests,
  type TimelineFeedItem,
} from "@/lib/timeline-pull-requests";
import { issueDecisionsOptions } from "@/data/queries/decisions";
import { getBatchDecisionCandidates } from "@/lib/decision-batch";
import { issuePullRequestsOptions } from "@/data/queries/github";
import { DecisionSummary, DecisionBatchEntry } from "./decision-summary";
import { PullRequestCard } from "./pull-request-card";
import { pendingPullRequests } from "@multica/core/github/pending-pull-requests";
import { ImageSequenceProvider } from "@/lib/markdown/image-sequence";
import { issueAttachmentsOptions } from "@/data/queries/issues";
import { useWorkspaceStore } from "@/data/workspace-store";
import type { ImageSequenceBlock } from "@multica/core/attachments/image-sequence";
import { useColorScheme } from "@/lib/use-color-scheme";
import { THEME } from "@/lib/theme";
import { useCommentSelectStore } from "@/data/comment-select-store";
import { useTimelineSortStore } from "@/data/stores/timeline-sort-store";
import {
  useCommentFocusStore,
  type CommentFocusIntent,
} from "@/data/stores/comment-focus-store";
import { useIssueReadStateStore } from "@/data/stores/issue-read-state-store";
import { computeReentryExpandedRoots } from "@/lib/comment-collapse-policy";
import {
  CommentLocateController,
  resolvePublishedRootIds,
} from "@/lib/comment-locate";
import { CommentGeometryRegistry } from "@/lib/comment-geometry";
import { commentIdsInPrefetchRange } from "@/lib/issue-reference-prefetch";
import { AnchorHighlightGate } from "@/lib/comment-anchor-highlight";
import { resolveCommentAnchor } from "@/lib/comment-anchor";
import {
  CommentAnchorProvider,
  type CommentAnchorApi,
} from "@/lib/comment-anchor-context";
import {
  assignChipStackSlots,
  computeBottomChipVisible,
  computeJumpChipVisible,
  computeTopChipVisible,
  distFromPhysicalTop,
  distToPhysicalEnd,
  shouldShowBottomChip,
  shouldShowTopChip,
  type ScrollGeometry,
} from "@/lib/timeline-scroll-metrics";
import { ScrollActivityTracker } from "@/lib/scroll-activity";
import { useT } from "@/lib/use-t";

interface Props {
  issue: Issue;
  entries: TimelineEntry[] | undefined;
  mode: TimelineSortMode;
  onModeChange: (mode: TimelineSortMode) => void;
  truncatedKinds?: readonly TimelineTruncationKind[];
  timelineLoading: boolean;
  refreshing: boolean;
  onRefresh: () => void;
  /** Inbox deep-link target. Root comment id OR reply id — replies live
   *  inline inside their parent's CommentCard, so a reply target scrolls
   *  to the parent's row and the card highlights the matching child. */
  highlightCommentId?: string;
  /** Per-tap nonce. Re-tapping the same inbox row produces the same
   *  `highlightCommentId` but a fresh nonce, which re-triggers the
   *  scroll-and-flash effect (without this, identical props short-circuit). */
  highlightNonce?: string;
  /** 决策中心 deep-link target (RUYI-494): a decision card id. A card is
   *  always a top-level timeline row — no thread-folding — so this reuses
   *  the bounded-locate controller with a decision-aware `findIndex` and
   *  flashes the card wrapper on `located`. Shares `highlightNonce`. */
  highlightDecisionId?: string;
  onOpenDecision?: (decisionId: string) => void;
  onOpenDecisionBatch?: () => void;
  /** RUYI-28 shared publish channel: called with the SERVER comment id
   *  whenever THIS user publishes a comment — composer success OR failed-
   *  comment Retry success. The timeline maps it to the owning root and
   *  expands it (see the just-published block below). */
  onCommentPublished?: (commentId: string) => void;
}

/** Imperative surface exposed to the issue screen (RUYI-28).
 *  `expandPublished(commentId)` is called by the composer path right
 *  after THIS user's comment is accepted, so the owning root renders
 *  expanded without relying on last-row heuristics. */
export interface TimelineListHandle {
  expandPublished: (commentId: string) => void;
}

/** How long the flash stays "claimed" before we let a new highlight take
 *  over. The fade-out itself is driven by the Reanimated sequence inside
 *  CommentCard, so this gate must cover the WHOLE visible schedule
 *  (`COMMENT_HIGHLIGHT_TOTAL_MS`) and not just its hold: clearing at the
 *  hold point flips the overlay's `active` to false mid-sequence, and its
 *  cleanup snaps opacity to 0 instead of letting the fade play.
 *
 *  RUYI-108 pulls this from 5s down to the shared schedule so all three
 *  clients flash for the same time. The 5s was budget for the reader to
 *  *manually* find an older target after a deep link landed at the bottom;
 *  the locate controller now scrolls to the row itself, so the extra
 *  seconds only widened the window in which a recycled row re-played the
 *  flash. */
const HIGHLIGHT_HOLD_MS = COMMENT_HIGHLIGHT_TOTAL_MS;

/** Pixel slack at the bottom edge — inside this band we treat the user as
 *  "already at bottom" so the new-comment chip doesn't fire for entries
 *  the user is already about to see. */
const AT_BOTTOM_SLACK_PX = 80;

/** Sentinel id for the "New since last view" divider row injected into the
 *  FlatList data. Picked because it can never collide with a real comment
 *  / activity uuid. */
const DIVIDER_ID = "__divider__";

/** Upper bound for the just-published id queue. Two or three publishes can
 *  realistically land before the refetch swaps optimistic ids; this cap
 *  simply stops a pathological burst from growing the queue unbounded.
 *  Overflow drops the OLDEST id — the earliest thread is the one the user
 *  has had the most time to expand by hand anyway. */
const PUBLISHED_QUEUE_MAX = 16;
const REPLY_VISIBILITY_UPDATE_THRESHOLD_PX = 240;
const EMPTY_ROWS: TimelineRow[] = [];

export const TimelineList = forwardRef<TimelineListHandle, Props>(
  function TimelineList(
    {
      issue,
      entries,
      mode,
      onModeChange,
      truncatedKinds = [],
      timelineLoading,
      refreshing,
      onRefresh,
      highlightCommentId,
      highlightDecisionId,
      onOpenDecision,
      onOpenDecisionBatch,
      highlightNonce,
      onCommentPublished,
    },
    ref,
  ) {
  const referenceTailVisibilityScope = useId();
  const { t } = useT("issues");
  const { colorScheme } = useColorScheme();
  // Top-level selection subscription gates the outer "tap-outside-to-dismiss"
  // Pressable below. When null, the Pressable stays disabled and every tap
  // passes through to comment cards / chip rows / reactions normally.
  const selectingId = useCommentSelectStore((s) => s.selectingId);

  const timelineSortHintSeen = useTimelineSortStore((state) => state.hintSeen);
  const setTimelineSortHintSeen = useTimelineSortStore((state) => state.setHintSeen);

  // Core owns threading, sorting, and activity coalescing. This layer only
  // bundles Core's ordered output for the mobile flat-list presentation.
  const timelineRowsModel = useMemo(
    () => (entries ? buildTimelineRowsModel(entries, mode) : null),
    [entries, mode],
  );
  const data = timelineRowsModel?.rows ?? EMPTY_ROWS;

  // Decision cards (RUYI-345): fetched per issue, interleaved among the
  // rows by created_at. Comment-specific consumers (threading, locate,
  // geometry) keep operating on `data`; only the rendered list is merged.
  const { data: decisionsData } = useQuery(
    issueDecisionsOptions(issue.id),
  );
  const merged = useMemo<TimelineListItem[]>(
    () => interleaveDecisions(data, decisionsData ?? []),
    [data, decisionsData],
  );
  // Linked PR cards (RUYI-634): same per-issue cache the pull-requests
  // modal reads (data/queries/github.ts — no WS subscription, pull-to-
  // refresh catches missed events). Runs AFTER the decisions merge; the
  // interleave never inserts past the trailing decision batch bar, so
  // RUYI-534's "bar is the very last row" invariant survives.
  const { data: pullRequestsData } = useQuery(
    issuePullRequestsOptions(issue.id),
  );
  const feed = useMemo<TimelineFeedItem[]>(
    () => {
      const rows = interleavePullRequests(merged, pullRequestsData?.pull_requests ?? []);
      const open = getBatchDecisionCandidates(decisionsData ?? []);
      if (open.length < 2) return rows;
      return [...rows, {
        batchBar: { open },
        entry: { id: DECISION_BATCH_BAR_ID, created_at: open[0]!.created_at },
      }];
    },
    [merged, pullRequestsData, decisionsData],
  );
  const canChangeTimelineSort =
    (timelineRowsModel?.stats.threadBlockCount ?? 0) >= 1 &&
    (timelineRowsModel?.stats.sortableBlockCount ?? 0) >= 2;

  // Every image on this screen, in render order: the description first, then
  // each comment row with its replies (MUL-5752). Tapping any of them opens
  // the lightbox at its real position so a swipe walks to the next.
  //
  // The description's attachments come from the same query IssueDescription
  // uses — TanStack Query dedupes it, so this adds no request.
  const wsId = useWorkspaceStore((s) => s.currentWorkspaceId);
  const { data: issueAttachments } = useQuery(
    issueAttachmentsOptions(wsId, issue.id),
  );
  const imageBlocks = useMemo<ImageSequenceBlock[]>(() => {
    const blocks: ImageSequenceBlock[] = [
      { content: issue.description, attachments: issueAttachments },
    ];
    for (const row of data) {
      if (row.entry.type !== "comment") continue;
      blocks.push({
        content: row.entry.content,
        attachments: row.entry.attachments,
        fallbackAttachments: issueAttachments,
      });
      for (const reply of row.replies) {
        blocks.push({
          content: reply.content,
          attachments: reply.attachments,
          fallbackAttachments: issueAttachments,
        });
      }
    }
    return blocks;
  }, [issue.description, issueAttachments, data]);

  const listRef = useRef<FlashListRef<TimelineFeedItem>>(null);
  // Gates single-shot per (commentId, nonce) tuple. Re-tap from inbox
  // bumps the nonce → ref no longer matches → effect re-fires.
  const lastStampRef = useRef<string | null>(null);
  const [highlightedId, setHighlightedId] = useState<string | null>(null);

  // ── "New since last view" divider ─────────────────────────────────────
  // Snapshot the last-viewed timestamp ONCE on mount. Subsequent WS
  // appends shouldn't shift the divider — the user wants a stable
  // "where I was when I came back" boundary. The store update happens on
  // unmount, gated on the user having actually scrolled past the divider.
  const lastViewedSnapshotRef = useRef<string | null | undefined>(undefined);
  if (lastViewedSnapshotRef.current === undefined) {
    lastViewedSnapshotRef.current =
      useLastViewedStore.getState().getLastViewed(issue.id) ?? null;
  }
  const dividerAnchorId = useMemo(() => {
    const snapshot = lastViewedSnapshotRef.current;
    if (!snapshot) return null;
    // First entry strictly newer than the snapshot anchors the divider;
    // divider draws ABOVE this row. If everything is older, no divider.
    // Scans the rendered feed so a decision or PR card can anchor it too.
    const found = feed.find((r) => r.entry.created_at > snapshot);
    return found ? found.entry.id : null;
  }, [feed]);
  const dividerScrolledPastRef = useRef(false);

  useEffect(() => {
    if (!highlightCommentId || data.length === 0) return;
    const stamp = `${highlightCommentId}:${highlightNonce ?? ""}`;
    if (lastStampRef.current === stamp) return;
    lastStampRef.current = stamp;

    setHighlightedId(highlightCommentId);
    // The fade-out timer lives in one place (keyed on `highlightedId`, see
    // the anchor-landing block below) so the two entry points — inbox deep
    // link and comment anchor — cannot each hold their own. It also fixes a
    // latent hole here: this effect re-ran on every `data.length` change,
    // and its cleanup cancelled the pending fade without arming a new one,
    // leaving a highlight stuck on screen whenever a comment arrived
    // inside the flash window.
  }, [highlightCommentId, highlightNonce, data.length]);

  // Focus-intent consumption lives after `dataWithDivider` is defined
  // (hook ordering: the memo must run before effects that read it).

  // Reset issue-scoped focus bookkeeping on unmount — the store is
  // session-only, and a stale intent for THIS issue must not fire again
  // when the user re-enters (approved scope: session-only state).
  useEffect(() => {
    const issueId = issue.id;
    return () => {
      useCommentFocusStore.getState().resetIssue(issueId);
    };
  }, [issue.id]);

  // ── New-comment-while-reading chip ────────────────────────────────────
  // After landing, if WS appends new entries while the user is NOT at the
  // bottom, surface a floating "↓ N new" chip instead of silently shifting
  // content below the viewport. Tapping the chip scrolls to bottom and
  // clears the counter; reaching the bottom by hand also clears it.
  const [newCount, setNewCount] = useState(0);
  const isAtBottomRef = useRef(true);
  const lastDataLenRef = useRef(0);
  useEffect(() => {
    const grew = data.length > lastDataLenRef.current;
    const diff = data.length - lastDataLenRef.current;
    lastDataLenRef.current = data.length;
    if (!grew) return;
    // `isAtBottomRef` defaults to `true` so the initial 0→N load is treated
    // as "user is already at the bottom" and the chip stays silent until a
    // later WS append arrives while the user is scrolled up.
    if (isAtBottomRef.current) return;
    setNewCount((prev) => prev + diff);
  }, [data.length]);

  // ── Independent "to bottom" / "to top" chips (RUYI-28 / RUYI-81) ──────
  // Purely physical pair: the bottom chip is visible when the viewport's
  // bottom edge is more than 48px from the FlashList content end; the top
  // chip (RUYI-81) is its exact mirror for the content start — visible
  // when scrolled more than 48px away from the header. Many issue actions
  // (status, priority, assignee) live in the header, so a long timeline
  // needs the way back up. Neither chip reads or writes the new-message
  // chip's state.
  //
  // RUYI-101 layers a SECOND, independent condition on top of this
  // geometry: recent scroll activity (see `scrollActive` below). Geometry
  // decides "would this jump be meaningful"; activity decides "does the
  // user want the affordance on screen right now". Both must hold —
  // computeJumpChipVisible. Keeping the two axes separate is what lets a
  // rotation or an async content resize refresh the geometry without ever
  // parking a chip over the text the user is reading.
  //
  // onScroll alone is NOT sufficient: it only fires once the user drags.
  // The chips must also recompute on mount, after data grows (WS append,
  // published comment, expansion resizing a row) and after the viewport
  // resizes (rotation, sheet). So every geometry source — scroll events,
  // FlashList's onContentSizeChange, the outer onLayout — writes into
  // `scrollGeoRef` and runs the SAME pure recompute (computeBottomChipVisible
  // + computeTopChipVisible). One decision function per chip, three
  // triggers, no divergent state.
  const scrollGeoRef = useRef<ScrollGeometry>({
    contentHeight: 0,
    offsetY: 0,
    viewportHeight: 0,
  });
  const referenceRangeUpdaterRef = useRef<(force?: boolean) => void>(() => {});
  const [farFromEnd, setFarFromEnd] = useState(false);
  const farFromEndRef = useRef(false);
  const setFarFromEndIfChanged = useCallback((next: boolean) => {
    if (farFromEndRef.current === next) return;
    farFromEndRef.current = next;
    setFarFromEnd(next);
  }, []);
  const [farFromStart, setFarFromStart] = useState(false);
  const farFromStartRef = useRef(false);
  const setFarFromStartIfChanged = useCallback((next: boolean) => {
    if (farFromStartRef.current === next) return;
    farFromStartRef.current = next;
    setFarFromStart(next);
  }, []);
  const recomputeChips = useCallback(() => {
    setFarFromEndIfChanged(computeBottomChipVisible(scrollGeoRef.current));
    setFarFromStartIfChanged(computeTopChipVisible(scrollGeoRef.current));
  }, [setFarFromEndIfChanged, setFarFromStartIfChanged]);

  // ── Scroll-activity gate (RUYI-101) ───────────────────────────────────
  // The jump chips are a transient affordance: they appear on scroll and
  // hide 3s after the last scroll event, so they never sit on top of the
  // text during a long read. Timing rules live in lib/scroll-activity.ts
  // (node-testable); this component only owns one tracker per mount and
  // disposes it on unmount so no timer survives into an unmounted tree.
  const [scrollActive, setScrollActive] = useState(false);
  const scrollActivityRef = useRef<ScrollActivityTracker | null>(null);
  if (!scrollActivityRef.current) {
    scrollActivityRef.current = new ScrollActivityTracker(setScrollActive);
  }
  const scrollActivity = scrollActivityRef.current;
  useEffect(() => {
    return () => {
      scrollActivity.dispose();
    };
  }, [scrollActivity]);
  const onJumpToBottom = useCallback(() => {
    listRef.current?.scrollToEnd({ animated: true });
  }, []);
  const onJumpToTop = useCallback(() => {
    // Offset 0 lands on the ListHeader (title / description / reactions),
    // which is exactly where the issue actions live (RUYI-81).
    listRef.current?.scrollToOffset({ offset: 0, animated: true });
  }, []);

  // Content size changes with async markdown passes, image natural sizes,
  // WS appends and root expansion/collapse. All of them can move the
  // content end — or the start, via MVCP's offset compensation — across a
  // 48px band without any scroll event.
  const handleContentSizeChange = useCallback(
    (w: number, h: number) => {
      scrollGeoRef.current.contentHeight = h;
      recomputeChips();
    },
    [recomputeChips],
  );
  // Viewport resize (rotation, split view, chrome shifts) — the wrapper
  // View's onLayout is the only geometry source that fires in that case.
  const handleListLayout = useCallback(
    (e: LayoutChangeEvent) => {
      const h = e.nativeEvent.layout.height;
      if (h <= 0 || h === scrollGeoRef.current.viewportHeight) return;
      scrollGeoRef.current.viewportHeight = h;
      recomputeChips();
    },
    [recomputeChips],
  );
  // First layout + first content measurement can land in either order (and
  // both may precede any scroll event) — this effect makes mount publish
  // the initial chip state from whatever geometry is already known.
  useEffect(() => {
    recomputeChips();
  }, [recomputeChips]);

  const handleScroll = useCallback(
    (e: NativeSyntheticEvent<NativeScrollEvent>) => {
      const { contentOffset, contentSize, layoutMeasurement } = e.nativeEvent;
      // RUYI-101: scrolling is the ONLY thing that arms the jump chips, and
      // it re-arms the 3s hide deadline on every frame of a long gesture.
      scrollActivity.notifyScroll();
      // Keep the geometry snapshot current for the non-scroll triggers.
      scrollGeoRef.current.contentHeight = contentSize.height;
      scrollGeoRef.current.offsetY = contentOffset.y;
      scrollGeoRef.current.viewportHeight = layoutMeasurement.height;
      referenceRangeUpdaterRef.current();
      const distFromBottom =
        contentSize.height - (contentOffset.y + layoutMeasurement.height);
      const wasAtBottom = isAtBottomRef.current;
      isAtBottomRef.current = distFromBottom < AT_BOTTOM_SLACK_PX;
      // Reaching the bottom clears the unread-new chip — same iMessage /
      // chat-app semantic: "I've caught up".
      if (!wasAtBottom && isAtBottomRef.current && newCount > 0) {
        setNewCount(0);
      }
      // Independent physical-end chip (RUYI-28): same pure decision the
      // mount / resize path uses.
      setFarFromEndIfChanged(
        shouldShowBottomChip(
          distToPhysicalEnd(
            contentSize.height,
            contentOffset.y,
            layoutMeasurement.height,
          ),
        ),
      );
      // Physical-start chip (RUYI-81): mirror decision over the raw offset.
      setFarFromStartIfChanged(
        shouldShowTopChip(distFromPhysicalTop(contentOffset.y)),
      );
    },
    [
      newCount,
      scrollActivity,
      setFarFromEndIfChanged,
      setFarFromStartIfChanged,
    ],
  );

  const onJumpToNew = useCallback(() => {
    listRef.current?.scrollToEnd({ animated: true });
    setNewCount(0);
  }, []);

  // ── Comments-directory focus intent (RUYI-28) ─────────────────────────
  // The comments modal writes {issueId, rootId, nonce} into the per-issue
  // focus store; we consume it here: expand the target root (collapse state
  // is session-scoped per issue, lifted into the store because FlashList
  // recycles rows and per-row useState resets), then bounded-locate it via
  // the extracted CommentLocateController (lib/comment-locate.ts) — its
  // adapter wiring is the block after `dataWithDivider`.
  const focus = useCommentFocusStore((s) => s.focus);
  const expandedRoots = useCommentFocusStore((s) => s.expandedRoots[issue.id]);
  const expandRoot = useCommentFocusStore((s) => s.expandRoot);

  // ── RUYI-78 re-entry collapse policy (read state) ─────────────────────
  // Owner target behavior (RUYI-78 acceptance ①): once an Issue has been
  // opened before, every later entry starts with each agent's
  // chronologically-last comment thread expanded and all other existing
  // comments collapsed; a first entry keeps the collapsed-by-default
  // RUYI-28 behavior. The decision rule itself lives in
  // lib/comment-collapse-policy.ts (node-testable).
  //
  // "Re-entry" must be read as of THIS mount: the snapshot reads the
  // store during render, which always precedes this component's own
  // markRead effect — so a first visit can never flag itself as a
  // re-entry, regardless of effect ordering against parent screens.
  // Same render-time ref pattern as lastViewedSnapshotRef above.
  const isReentryRef = useRef<boolean | undefined>(undefined);
  if (isReentryRef.current === undefined) {
    isReentryRef.current = useIssueReadStateStore.getState().isRead(issue.id);
  }
  useEffect(() => {
    useIssueReadStateStore.getState().markRead(issue.id);
  }, [issue.id]);

  // Applied at most once per mount, on the first non-empty data render —
  // "既有 Comment" means the timeline as the user finds it on entry; WS
  // arrivals later in the visit follow the collapsed default and are
  // picked up by the policy on the NEXT entry. The policy only ADDS
  // expansions (expandRoot), so it cannot fight the directory focus,
  // deep-link, or just-published channels — an explicitly-opened thread
  // always wins over the default set.
  const reentryAppliedRef = useRef(false);
  useEffect(() => {
    if (!isReentryRef.current || reentryAppliedRef.current) return;
    if (data.length === 0) return;
    reentryAppliedRef.current = true;
    for (const rootId of computeReentryExpandedRoots(data)) {
      expandRoot(issue.id, rootId);
    }
  }, [data, issue.id, expandRoot]);

  const focusForIssue: CommentFocusIntent | null =
    focus && focus.issueId === issue.id ? focus : null;

  // ── Inject divider as a sentinel row before its anchor entry ──────────
  // FlatList wants a flat data[] and a stable key per row. Rather than
  // teach the renderer about "items + dividers" via a union type, fake a
  // TimelineRow with a sentinel id; renderItem checks the id first.
  const dataWithDivider = useMemo<TimelineFeedItem[]>(() => {
    if (!dividerAnchorId) return feed;
    const anchorIdx = feed.findIndex((r) => r.entry.id === dividerAnchorId);
    if (anchorIdx <= 0) return feed;
    const divider: TimelineListItem = {
      // Cast: this entry is a synthetic marker, not a real TimelineEntry —
      // renderItem keys off `id === DIVIDER_ID` and never reads other fields.
      entry: {
        id: DIVIDER_ID,
        type: "activity",
        created_at: "",
        actor_type: "",
        actor_id: "",
      } as unknown as TimelineEntry,
      replies: [],
    };
    return [...feed.slice(0, anchorIdx), divider, ...feed.slice(anchorIdx)];
  }, [feed, dividerAnchorId]);

  // ── Bounded-locate controller wiring (RUYI-28) ────────────────────────
  // Sequencing lives in lib/comment-locate.ts; this block only injects
  // side effects. The controller re-reads the CURRENT list through these
  // refs (data memo, list ref, viewability set), so the consuming effect
  // below can stay stable across re-renders — a run started for nonce N
  // keeps working with fresh data rather than a stale closure, which was
  // the race that previously ate consumed intents (64ms cleanup).
  const dataRef = useRef(dataWithDivider);
  dataRef.current = dataWithDivider;
  const viewableIdsRef = useRef<Set<string>>(new Set());
  const rowIndexById = useMemo(
    () => new Map(dataWithDivider.map((row, index) => [row.entry.id, index])),
    [dataWithDivider],
  );
  const lastReferenceRangeOffsetRef = useRef<number | null>(null);
  const referenceCandidateIds = useMemo(() => {
    const ids = new Set<string>();
    for (const row of dataWithDivider) {
      if (!("replies" in row) || row.entry.type !== "comment") continue;
      if (hasPotentialIssueReference(row.entry.content ?? "")) {
        ids.add(row.entry.id);
      }
      for (const reply of row.replies) {
        if (hasPotentialIssueReference(reply.content ?? "")) ids.add(reply.id);
      }
    }
    return ids;
  }, [dataWithDivider]);
  // RUYI-108 行内几何：回复与 root 共用一行，行级 viewability 判不出被引用的
  // 回复是否真的入屏，控制器的行内校正靠卡片上报的这份测量值。
  const geometryRef = useRef(new CommentGeometryRegistry());
  const updateReferenceTailRange = useCallback((force = false) => {
    const viewport = scrollGeoRef.current;
    const previousOffset = lastReferenceRangeOffsetRef.current;
    if (
      !force &&
      previousOffset !== null &&
      Math.abs(viewport.offsetY - previousOffset) <
        REPLY_VISIBILITY_UPDATE_THRESHOLD_PX
    ) {
      return;
    }
    lastReferenceRangeOffsetRef.current = viewport.offsetY;

    const visibleIndexes = [...viewableIdsRef.current]
      .map((id) => rowIndexById.get(id))
      .filter((index): index is number => index !== undefined);
    const next =
      referenceCandidateIds.size > 0
        ? commentIdsInPrefetchRange(dataWithDivider, visibleIndexes)
        : new Set<string>();
    const nextBodies = new Set<string>();
    const firstItemOffset = listRef.current?.getFirstItemOffset() ?? null;
    if (
      referenceCandidateIds.size > 0 &&
      firstItemOffset != null &&
      viewport.viewportHeight > 0
    ) {
      const nearTop = viewport.offsetY - 600;
      const nearBottom = viewport.offsetY + viewport.viewportHeight + 600;
      const rowTops = new Map<string, number | null>();
      const rowTopOf = (rootId: string) => {
        if (rowTops.has(rootId)) return rowTops.get(rootId) ?? null;
        const index = rowIndexById.get(rootId);
        const top =
          index === undefined ? null : listRef.current?.getLayout(index)?.y ?? null;
        rowTops.set(rootId, top);
        return top;
      };
      for (const commentId of geometryRef.current.commentIds()) {
        const rect = geometryRef.current.resolve(
          commentId,
          rowTopOf,
          firstItemOffset,
        );
        if (
          rect &&
          rect.top + rect.height >= nearTop &&
          rect.top <= nearBottom
        ) {
          next.add(commentId);
          if (referenceCandidateIds.has(commentId)) {
            nextBodies.add(commentId);
          }
        }
      }
    }
    for (const id of next) {
      if (!referenceCandidateIds.has(id)) next.delete(id);
    }
    replaceIssueReferenceTailVisibleIds(referenceTailVisibilityScope, next);
    if (
      referenceCandidateIds.size > 0 &&
      firstItemOffset != null &&
      viewport.viewportHeight > 0
    ) {
      replaceIssueCommentBodyVisibleIds(
        referenceTailVisibilityScope,
        nextBodies,
      );
    }
  }, [
    dataWithDivider,
    referenceCandidateIds,
    referenceTailVisibilityScope,
    rowIndexById,
  ]);
  useEffect(
    () => () => {
      clearIssueReferenceTailVisibility(referenceTailVisibilityScope);
      clearIssueCommentBodyVisibility(referenceTailVisibilityScope);
    },
    [referenceTailVisibilityScope],
  );
  referenceRangeUpdaterRef.current = updateReferenceTailRange;
  // RUYI-108 高亮起算闸门：点击只武装，定位流程结束才起算那 1.7s 播放。
  const highlightGateRef = useRef(new AnchorHighlightGate());

  const controllerRef = useRef<CommentLocateController | null>(null);
  if (!controllerRef.current) {
    controllerRef.current = new CommentLocateController(
      {
        findIndex: (rootId) => {
          // Indexes must match the RENDERED list — `dataRef.current` holds
          // the merged rows+decisions array. Comment targets match comment
          // rows; decision targets (RUYI-494 deep link) match card rows —
          // ids never collide (different tables), so one pass serves both.
          const idx = dataRef.current.findIndex(
            (r) =>
              ("decision" in r && r.decision.id === rootId) ||
              (!("decision" in r) &&
                !("batchBar" in r) &&
                !("pullRequest" in r) &&
                r.entry.type === "comment" &&
                r.entry.id === rootId),
          );
          return idx;
        },
        getLayout: (index) => {
          const layout = listRef.current?.getLayout(index);
          return layout ?? null;
        },
        scrollToIndex: (index) => {
          // Place the row near the top of the viewport so the thread
          // reads top-down; the small offset clears the header overlap.
          return listRef.current
            ? listRef.current.scrollToIndex({
                index,
                animated: true,
                viewPosition: 0,
                viewOffset: 8,
              })
            : Promise.reject(new Error("list not mounted"));
        },
        isViewable: (rootId) => viewableIdsRef.current.has(rootId),
        // 行内校正的三件套：目标在**原生滚动坐标系**里的矩形、当前视口、
        // 直接按偏移滚动。行没有布局、卡片还没量到、或列表尚未挂载时返回
        // null，控制器会按有界重试再来。
        //
        // 坐标必须统一：`getLayout(i).y` 是 item 区坐标，不含
        // ListHeaderComponent 与顶部内边距；而 `getViewport()` 读的
        // `contentOffset.y` 和下面的 `scrollToOffset`（FlashList 默认
        // `skipFirstItemOffset: true`）都是原生滚动坐标。差值就是
        // `getFirstItemOffset()`。Issue 头部（标题 + 描述 + 反应行）在真机
        // 上是几百像素，漏掉这一段会让二次滚动始终停在目标上方，把有界重试
        // 烧光后判 `layout` 失败。
        measureTarget: (targetId) =>
          geometryRef.current.resolve(
            targetId,
            (rootId) => {
              // Same dual-target match as `findIndex` above — decision ids
              // resolve to their card row, comment ids to comment rows.
              const idx = dataRef.current.findIndex(
                (r) =>
                  ("decision" in r && r.decision.id === rootId) ||
                  (!("decision" in r) &&
                    !("batchBar" in r) &&
                    !("pullRequest" in r) &&
                    r.entry.type === "comment" &&
                    r.entry.id === rootId),
              );
              if (idx < 0) return null;
              const layout = listRef.current?.getLayout(idx);
              return layout ? layout.y : null;
            },
            listRef.current?.getFirstItemOffset() ?? null,
          ),
        getViewport: () => ({
          offsetY: scrollGeoRef.current.offsetY,
          height: scrollGeoRef.current.viewportHeight,
        }),
        scrollToOffset: (offset) => {
          listRef.current?.scrollToOffset({ offset, animated: true });
        },
        schedule: (fn, ms) => {
          const id = setTimeout(fn, ms);
          return { cancel: () => clearTimeout(id) };
        },
      },
      (result) => {
        const setStatusFn = useCommentFocusStore.getState().setStatus;
        if (result.status === "located") {
          setStatusFn({ phase: "located", nonce: result.nonce });
        } else {
          setStatusFn({
            phase: "failed",
            nonce: result.nonce,
            reason: result.reason ?? "timeout",
          });
        }
        // 锚点高亮在**这一刻**才起算（RUYI-108 第三轮）。点击起算的旧写法
        // 让 1.7s 的高亮和一条最长 4s 的定位路径赛跑：折叠展开、行布局重试、
        // 行内校正各自都能吃掉一秒以上，慢路径下目标最终入屏而高亮早已播完。
        // 失败也放行——目标可能一直就在视口里、只是没拿到 viewability 确认，
        // 静默会让用户觉得点击没反应。闸门按 nonce 防串扰（连点两个引用时，
        // 先前那次的迟到回调不得点亮后一次的目标）。
        const pending = highlightGateRef.current.settle(result.nonce);
        if (pending) setHighlightedId(pending);
      },
    );
  }
  const locateController = controllerRef.current;

  // Cancel the in-flight run on unmount without emitting a result — the
  // armed highlight goes with it (no result callback will ever fire).
  useEffect(() => {
    const gate = highlightGateRef.current;
    return () => {
      locateController.cancel();
      gate.disarm();
    };
  }, [locateController]);

  // Feed the controller every viewability edge — it no-ops unless a run
  // is awaiting on-screen confirmation (see the stable forwarder below
  // for why the FlashList-visible callback identity must not change).
  const handleLocateViewable = useCallback(() => {
    locateController.confirmViewable();
  }, [locateController]);

  // Consume a comments-directory focus intent: expand the target root and
  // hand the intent to the locate controller. The controller is
  // idempotent per nonce, so effect re-runs with an unchanged intent are
  // harmless; a fresh nonce (user re-tap or Retry in the modal) always
  // starts a new bounded run. Skipped while the timeline data hasn't
  // arrived — the effect re-fires when `dataWithDivider.length` moves.
  useEffect(() => {
    if (!focusForIssue || dataWithDivider.length === 0) return;
    expandRoot(issue.id, focusForIssue.rootId);
    locateController.start({
      issueId: focusForIssue.issueId,
      rootId: focusForIssue.rootId,
      targetId: focusForIssue.targetId,
      nonce: focusForIssue.nonce,
    });
  }, [
    focusForIssue,
    dataWithDivider.length,
    issue.id,
    expandRoot,
    locateController,
  ]);

  // ── 决策中心 deep link (RUYI-494) ──────────────────────────────────────
  // A card is always a top-level row, so unlike the inbox comment link there
  // is no land-at-bottom dance: run the bounded-locate controller straight
  // at the card (same sequencing as the comments directory — layout probe,
  // animated scroll, viewability proof), and arm the shared highlight gate
  // so the flash starts when the card is actually on screen. The nonce is a
  // local counter keyed on the (decisionId, h) stamp — re-tapping the same
  // row re-fires exactly like the inbox `h` idiom. Waits for the card to be
  // present in `merged` (decisions query may resolve after the timeline);
  // the stamp ref is only consumed once present, so the effect re-runs on
  // the next data change and starts then.
  const lastDecisionStampRef = useRef<string | null>(null);
  const decisionNonceRef = useRef(0);
  useEffect(() => {
    if (!highlightDecisionId || feed.length === 0) return;
    const stamp = `${highlightDecisionId}:${highlightNonce ?? ""}`;
    if (lastDecisionStampRef.current === stamp) return;
    const present = feed.some(
      (item) => "decision" in item && item.decision.id === highlightDecisionId,
    );
    if (!present) return;
    lastDecisionStampRef.current = stamp;
    const nonce = ++decisionNonceRef.current;
    setHighlightedId(null);
    highlightGateRef.current.arm(highlightDecisionId, nonce);
    locateController.start({
      issueId: issue.id,
      rootId: highlightDecisionId,
      nonce,
    });
  }, [
    highlightDecisionId,
    highlightNonce,
    feed,
    issue.id,
    locateController,
  ]);

  // ── Comment anchor landing (RUYI-108) ─────────────────────────────────
  // `mention://comment/<id>` tapped anywhere in this timeline's markdown.
  // Reuses both existing mechanisms rather than adding a third scroll
  // path: the focus store expands + bounded-locates the owning ROOT, and
  // `highlightedId` flashes the referenced comment itself (which may be a
  // reply inside that root — CommentCard already distinguishes the two).
  //
  // 引用的目标是回复时，仅把 root 行滚进视口不算到位（root 与全部回复共用
  // 一行，长线程里目标可能仍在屏外）。`targetId` 一并交给控制器，由它在行
  // 落位后按行内几何做二次校正，直到目标本身入屏。
  //
  // Resolution reads only `dataRef` (rows already in the client). A miss
  // — deleted, not permitted, another issue, or simply not fetched — gets
  // one haptic and nothing else: no request, no author, no excerpt. Any
  // fetch-to-check would turn a render-only anchor into an
  // existence-probing endpoint for comments the reader cannot see.
    const focusCommentAnchor = useCallback(
      (commentId: string) => {
        // Cast: resolveCommentAnchor only reads comment rows (filters on
        // entry.type); decision items are skipped — see lib/timeline-decisions.
        const outcome = resolveCommentAnchor(
          dataRef.current as TimelineRow[],
          commentId,
        );
      if (outcome.kind === "unavailable") {
        void Haptics.notificationAsync(
          Haptics.NotificationFeedbackType.Warning,
        );
        return;
      }
      // Re-tapping the same anchor must replay: requestFocus mints a fresh
      // nonce, and clearing the flash first lets the identical id re-enter
      // `highlightedId` (a same-value setState would otherwise no-op and
      // the second tap would look dead).
      setHighlightedId(null);
      useCommentFocusStore
        .getState()
        .requestFocus(issue.id, outcome.rootId, outcome.commentId);
      // 高亮不在这里起算——只武装。定位可能要展开折叠线程、重试行布局、
      // 做多轮行内校正，起算点在控制器的结果回调里（见上）。nonce 取
      // requestFocus 刚刚铸好的那一个，闸门据此拒绝迟到的旧回调。
      const nonce = useCommentFocusStore.getState().focus?.nonce;
      if (nonce != null) {
        highlightGateRef.current.arm(outcome.commentId, nonce);
      }
    },
    [issue.id],
  );
  const reportGeometry = useCallback<CommentAnchorApi["reportGeometry"]>(
    (commentId, rect) => geometryRef.current.report(commentId, rect),
    [],
  );
  const forgetGeometry = useCallback<CommentAnchorApi["forgetGeometry"]>(
    (commentId) => geometryRef.current.forget(commentId),
    [],
  );
  const commentAnchorApi = useMemo<CommentAnchorApi>(
    () => ({
      focus: focusCommentAnchor,
      reportGeometry,
      forgetGeometry,
    }),
    [focusCommentAnchor, reportGeometry, forgetGeometry],
  );

  // The flash set above has no timer of its own (the inbox path's timer is
  // keyed on `highlightCommentId`, which an anchor tap never changes), so
  // clear it on the same shared budget every other highlight uses.
  useEffect(() => {
    if (!highlightedId) return;
    const fade = setTimeout(() => setHighlightedId(null), HIGHLIGHT_HOLD_MS);
    return () => clearTimeout(fade);
  }, [highlightedId]);

  // ── Just-published auto-expand (RUYI-28) ──────────────────────────────
  // ONLY local-authoring paths: when THIS user publishes a comment — via
  // the composer OR a failed-comment Retry — the owning root must render
  // expanded (a new root defaults to collapsed, and a reply can land in a
  // root this user never expanded). The server comment id arrives through
  // `expandPublished` and is mapped to its root with
  // `resolvePublishedRootIds` over the CURRENT rows. Other users' WS
  // arrivals are deliberately NOT auto-expanded.
  //
  // A small FIFO queue, not a single slot: two quick consecutive posts
  // (root then reply, or reply-then-reply) both arrive before the timeline
  // refetch lands; a single-slot ref forgot the first id and left that
  // thread collapsed. Bounded so a pathological burst cannot grow it —
  // the cap far exceeds any realistic consecutive-publish burst, and the
  // batched resolver keeps the effect O(rows + queue).
  const publishedQueueRef = useRef<string[]>([]);
  const expandPublished = useCallback((commentId: string) => {
    const queue = publishedQueueRef.current;
    queue.push(commentId);
    if (queue.length > PUBLISHED_QUEUE_MAX) queue.shift();
  }, []);
  useEffect(() => {
    const queue = publishedQueueRef.current;
    if (queue.length === 0) return;
    // Batched resolve keeps this O(rows + queue) even for a burst. Cast:
    // the lib only reads comment rows (filters on entry.type) and decision
    // items never satisfy that check — see lib/timeline-decisions.
    const byPublishedId = resolvePublishedRootIds(
      dataWithDivider as TimelineRow[],
      queue,
    );
    if (byPublishedId.size === 0) return; // optimistic rows not in the
    // cache yet — retry on the next data change; giving up is fine (the
    // rows still render, just collapsed — the user can tap them).
    publishedQueueRef.current = queue.filter(
      (id) => !byPublishedId.has(id),
    );
    for (const rootId of byPublishedId.values()) {
      expandRoot(issue.id, rootId);
    }
  }, [dataWithDivider, issue.id, expandRoot]);
  useImperativeHandle(
    ref,
    () => ({ expandPublished }),
    [expandPublished],
  );

  // Viewability serves two consumers:
  //   1. the unread-divider "scrolled past" detector below, and
  //   2. the locate controller's on-screen confirmation — a scroll promise
  //      resolving does NOT prove the row is visible, so the run only
  //      reaches `located` when the target's id is in this snapshot.
  // The snapshot is a ref (not state): both consumers are event-driven and
  // never render from it, so no re-render is needed per scroll frame.
  const viewabilityConfig = useMemo(
    () => ({ itemVisiblePercentThreshold: 1 }),
    [],
  );
  const handleViewableItemsChanged = useCallback(
    ({ viewableItems }: { viewableItems: ViewToken[] }) => {
      viewableIdsRef.current = new Set(
        viewableItems
          .map((v) => v.item)
          .filter((row): row is NonNullable<typeof row> => !!row)
          .flatMap((row) =>
            "decision" in row
              ? // 决策卡目标（RUYI-494 深链）也以 entry.id（= decision.id）
                // 进入快照，控制器的 viewability 确认才能覆盖卡片行。
                [row.entry.id]
              : (row as TimelineRow).entry?.type === "comment"
                ? [(row as TimelineRow).entry.id]
                : [],
          ),
      );
      referenceRangeUpdaterRef.current(true);
      handleLocateViewable();
      if (!dividerAnchorId) return;
      if (dividerScrolledPastRef.current) return;
      const dividerIdx = dataWithDivider.findIndex(
        (r) => r.entry.id === DIVIDER_ID,
      );
      if (dividerIdx < 0) return;
      const minVisibleIdx = viewableItems.reduce(
        (acc, v) => (v.index != null && v.index < acc ? v.index : acc),
        Number.POSITIVE_INFINITY,
      );
      if (minVisibleIdx > dividerIdx) {
        dividerScrolledPastRef.current = true;
      }
    },
    [dividerAnchorId, dataWithDivider, handleLocateViewable],
  );
  // FlashList v2 captures `viewabilityConfigCallbackPairs` at mount —
  // "Changing viewabilityConfig on the fly is not supported." So we wrap
  // the handler in a stable ref-backed forwarder and pass a frozen pairs
  // array. The inner closure still updates with deps (dividerAnchorId,
  // dataWithDivider), but the prop identity FlashList sees is stable.
  const handlerRef = useRef(handleViewableItemsChanged);
  useEffect(() => {
    handlerRef.current = handleViewableItemsChanged;
  }, [handleViewableItemsChanged]);
  const stableViewabilityHandler = useCallback(
    (info: { viewableItems: ViewToken[] }) => handlerRef.current(info),
    [],
  );
  const viewabilityCallbackPairs = useRef([
    {
      viewabilityConfig,
      onViewableItemsChanged: stableViewabilityHandler,
    },
  ]);

  // On unmount, mark the issue's timeline as "viewed up to now" if the
  // user has either (a) scrolled past the divider or (b) had no divider
  // because everything was already older than their previous visit.
  // Otherwise leave the snapshot alone so a next visit preserves the
  // "where I was" line.
  const markViewed = useLastViewedStore((s) => s.markViewed);
  useEffect(() => {
    const issueId = issue.id;
    return () => {
      if (!dividerAnchorId || dividerScrolledPastRef.current) {
        markViewed(issueId);
      }
    };
    // We intentionally bind the cleanup to the issueId-snapshot only —
    // re-running on `dividerAnchorId` changes would lose the original
    // anchor's "scrolled past" state if WS extended the timeline mid-read.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [issue.id]);

  const ListHeader = (
    <View>
      <IssueHeaderCard issue={issue} />
      <IssueDescription issueId={issue.id} description={issue.description} />
      <IssueTaskLedger issueId={issue.id} />
      <IssueReactionRow issue={issue} />
      {canChangeTimelineSort ? (
        <View className="px-4 pt-3 gap-2 border-t border-border">
          <Text className="text-xs font-medium text-muted-foreground">
            {t("timeline.sort.label", "Comment order")}
          </Text>
          <Tabs
            value={mode}
            onValueChange={(nextMode) => {
              if (nextMode === "recent-comment" || nextMode === "created") {
                onModeChange(nextMode);
              }
            }}
          >
            <TabsList accessibilityLabel={t("timeline.sort.label", "Comment order")}>
              <TabsTrigger value="recent-comment">
                <Text>{t("timeline.sort.recent_comment", "Recent comment")}</Text>
              </TabsTrigger>
              <TabsTrigger value="created">
                <Text>{t("timeline.sort.created", "Created time")}</Text>
              </TabsTrigger>
            </TabsList>
          </Tabs>
          {!timelineSortHintSeen ? (
            <View className="flex-row items-start gap-2">
              <Text className="flex-1 text-xs text-muted-foreground">
                {t(
                  "timeline.sort.hint",
                  "Threads are ordered by created time by default. Switch to Recent comment to read by latest activity.",
                )}
              </Text>
              <Pressable
                accessibilityRole="button"
                accessibilityLabel={t("timeline.sort.dismiss", "Dismiss sorting hint")}
                hitSlop={8}
                onPress={setTimelineSortHintSeen}
              >
                <Ionicons name="close" size={16} color={THEME[colorScheme].mutedForeground} />
              </Pressable>
            </View>
          ) : null}
        </View>
      ) : null}
      {truncatedKinds.length > 0 ? (
        <View className="px-4 pt-3">
          <Text className="text-xs text-muted-foreground">
            {t("timeline.truncation.hint", "Earlier timeline content has not been loaded.")}
          </Text>
        </View>
      ) : null}
      <View className="px-4 pt-4 pb-2 border-t border-border">
        <Text className="text-xs uppercase tracking-wider text-muted-foreground font-medium">
          {t("detail.activity_section", "Activity")}
        </Text>
      </View>
      {timelineLoading && (!entries || entries.length === 0) ? (
        <View className="py-6 items-center">
          <ActivityIndicator />
        </View>
      ) : null}
    </View>
  );

  // When a fresh inbox deep-link arrives AND timeline data has loaded, force
  // a FlashList remount so `getInitialScrollIndex()` re-runs with
  // `startRenderingFromBottom: true` and lands on the last data item. If we
  // mounted before data arrived, FlashList's one-shot initial-scroll
  // (useRecyclerViewController.applyInitialScrollIndex, gated on
  // `initialScrollCompletedRef`) would have already declared completion at
  // length 0 and never re-fire. Switching the key when data goes empty →
  // non-empty under a live highlight is the cheapest way to re-arm it.
  const hasData = dataWithDivider.length > 0;
  const flashListKey =
    highlightCommentId && hasData
      ? `hl-${highlightNonce ?? "0"}`
      : "list";

  return (
    <CommentAnchorProvider value={commentAnchorApi}>
    <ImageSequenceProvider blocks={imageBlocks}>
    <View className="flex-1">
      {/* Outer Pressable owns the "tap anywhere outside the selected
          comment to exit text-selection mode" gesture. Disabled when
          no comment is selected → layout-only wrapper, every tap passes
          through to cells / chips / reactions.

          On Android the layer is ALSO disabled while a comment is in
          selection mode: an enabled Pressable claims the JS responder
          for every touch (Pressability's onStartShouldSetResponder),
          and that claim starves the native TextView selection pipeline —
          the long-press on the now-bare selectable body (see
          comment-card.tsx `if (isSelecting) return body;`) never reaches
          Android's text-selection machinery, so no selection ever
          appears, and on release Pressability's compensating onPress
          fired clear(), wiping the fresh mode (RUYI-416 rework,
          defect 1; QA's control experiment saw selection work only with
          this layer disabled). Disabled here, no JS view is in the
          negotiation: the native long-press starts the selection with
          handles, nothing JS-side fires on release, and the mode
          survives. Android exit paths: scroll (onScrollBeginDrag →
          clear) or long-press another comment body.

          iOS keeps the enabled tap-anywhere-to-dismiss layer, taps on
          the selected comment included (UIKit's selection isn't blocked
          by the JS claim) — unchanged from the first round. */}
      <Pressable
        onPress={
          selectingId
            ? () => useCommentSelectStore.getState().clear()
            : undefined
        }
        disabled={!selectingId || Platform.OS === "android"}
        style={{ flex: 1 }}
        testID="timeline-select-dismiss-layer"
      >
      <FlashList
        key={flashListKey}
        ref={listRef}
        data={dataWithDivider}
        keyExtractor={(row) => row.entry.id}
        ListHeaderComponent={ListHeader}
        onLayout={handleListLayout}
        onContentSizeChange={handleContentSizeChange}
        // Drag-to-dismiss keyboard — when the user scrolls the timeline
        // while the composer keyboard is up, the keyboard slides down
        // interactively (iMessage / WhatsApp / Slack idiom). Pairs with the
        // composer's `onBlur` → auto-collapse to pill: scroll dismisses
        // keyboard → TextInput blurs → composer collapses if empty.
        keyboardDismissMode="on-drag"
        // Tap-on-row inside the list (long-press a comment, tap a
        // reaction) should still register even when the keyboard is up.
        keyboardShouldPersistTaps="handled"
        // FlashList v2 MVCP. `startRenderingFromBottom` only applies when a
        // deep-link is active — a normal issue-open lands at the top so the
        // user sees the header (title, description, status) first. After
        // initial paint the (always-on) MVCP keeps visible content stable
        // when upper rows resize via async markdown / WS events; we do NOT
        // set `autoscrollToBottomThreshold` because timeline uses an
        // explicit "↓ N new" chip instead of silently following appends.
        maintainVisibleContentPosition={{
          startRenderingFromBottom: !!highlightCommentId,
        }}
        // "Activity" is a section heading, not a sibling row — it should
        // hug the first entry the way iOS Settings / Linear sections do.
        // 4 px is just enough breathing room without making the heading
        // float above the list. (12 px = row-to-row gap, wrong here.)
        ListHeaderComponentStyle={{ marginBottom: 4 }}
        ItemSeparatorComponent={RowSeparator}
        renderItem={({ item }) => {
          if (item.entry.id === DIVIDER_ID) {
            return <UnreadDivider />;
          }
          if ("decision" in item) {
            // 决策中心深链落地闪现（RUYI-494）：着色与 CommentCard 的
            // RootHighlightOverlay 同款（border-brand/50 + bg-brand/5，
            // 对应 web 的 ring-2 ring-brand/50 bg-brand/5）。
            const highlighted = highlightedId === item.decision.id;
            return (
              <View
                className={
                  highlighted
                    ? "rounded-2xl border-2 border-brand/50 bg-brand/5"
                    : undefined
                }
              >
                <Pressable
                  accessibilityRole="button"
                  onPress={() => onOpenDecision?.(item.decision.id)}
                  testID={`decision-summary-${item.decision.id}`}
                >
                  <DecisionSummary decision={item.decision} />
                </Pressable>
              </View>
            );
          }
          if ("batchBar" in item) {
            return (
              <Pressable
                accessibilityRole="button"
                onPress={onOpenDecisionBatch}
                testID="decision-batch-entry"
              >
                <DecisionBatchEntry openCount={item.batchBar.open.length} />
              </Pressable>
            );
          }
          if ("pullRequest" in item) {
            return <PullRequestCard pr={item.pullRequest} />;
          }
          return item.entry.type === "comment" ? (
            <CommentCard
              entry={item.entry}
              replies={item.replies}
              issueId={issue.id}
              issueIdentifier={issue.identifier}
              highlightedCommentId={highlightedId}
              forceExpanded={
                expandedRoots ? expandedRoots.has(item.entry.id) : false
              }
              onCommentPublished={onCommentPublished}
              referenceTailVisibilityScope={referenceTailVisibilityScope}
            />
          ) : (
            <ActivityRow entry={item.entry} />
          );
        }}
        // Recycle cells within one row kind — a recycled comment cell must
        // never re-mount as a decision card (or vice versa).
        getItemType={(item): string => {
          if (item.entry.id === DIVIDER_ID) return "divider";
          if ("decision" in item) return "decision";
          if ("batchBar" in item) return "decision-batch-bar";
          if ("pullRequest" in item) return "pull-request";
          return item.entry.type;
        }}
        onScroll={handleScroll}
        // Any user-initiated scroll exits comment text-selection mode —
        // matches iMessage's behavior where scrolling implicitly commits /
        // dismisses the selection caret. Hooks both drag-start and the
        // momentum kick after a flick so a fast scroll can't escape.
        onScrollBeginDrag={() =>
          useCommentSelectStore.getState().clear()
        }
        onMomentumScrollBegin={() =>
          useCommentSelectStore.getState().clear()
        }
        viewabilityConfigCallbackPairs={viewabilityCallbackPairs.current}
        refreshControl={
          <RefreshControl refreshing={refreshing} onRefresh={onRefresh} />
        }
        ListFooterComponent={
          <PendingPullRequestFooter
            pullRequests={pendingPullRequests(pullRequestsData?.pull_requests ?? [])}
          />
        }
        contentContainerStyle={{ paddingBottom: 16 }}
      />
      </Pressable>
      {/* Three independent chips (RUYI-28 / RUYI-81 / RUYI-101):
            · "↓ N new"   — bottom-anchored, unread arrivals while scrolled
                            up. Persistent: it carries state the user must
                            not lose, so scroll activity does NOT gate it.
            · "To bottom" — bottom-anchored, geometry AND scroll activity.
            · "To top"    — TOP-anchored (RUYI-101). Its target, the issue
                            header, is up there, and pulling it out of the
                            bottom stack stops the three chips from piling
                            up over the composer. Same activity gate.
          The two bottom chips share slots via assignChipStackSlots so they
          never overlap; the top chip needs no slot of its own. */}
      {(() => {
        const showBottom = computeJumpChipVisible(farFromEnd, scrollActive);
        const showTop = computeJumpChipVisible(farFromStart, scrollActive);
        const slots = assignChipStackSlots({
          newChip: newCount > 0,
          bottomChip: showBottom,
        });
        return (
          <>
            {newCount > 0 ? (
              <NewCommentChip count={newCount} onPress={onJumpToNew} slot={slots.newChip} />
            ) : null}
            {showBottom ? <BottomChip onPress={onJumpToBottom} slot={slots.bottomChip} /> : null}
            {showTop ? <TopChip onPress={onJumpToTop} /> : null}
          </>
        );
      })()}
    </View>
    </ImageSequenceProvider>
    </CommentAnchorProvider>
  );
  },
);

/**
 * 12 px vertical gap between every timeline row. FlashList ignores
 * `gap-*` on `contentContainer`, so the spacing is supplied via this
 * separator component — same pattern as chat-message-list.tsx.
 */
function RowSeparator() {
  return <View style={{ height: 12 }} />;
}

function PendingPullRequestFooter({
  pullRequests,
}: {
  pullRequests: ReturnType<typeof pendingPullRequests>;
}) {
  const { t } = useT("issues");

  if (pullRequests.length === 0) return null;

  return (
    <View
      className="mt-4 border-t border-border/60 pt-4"
      testID="pending-pull-requests-section"
    >
      <Text className="mb-2 px-4 text-xs font-medium text-muted-foreground">
        {t("detail.section_pending_pull_requests", "Pending merge PRs")}
      </Text>
      <View className="gap-3">
        {pullRequests.map((pr) => (
          <PullRequestCard
            key={`${pr.provider ?? "github"}:${pr.id}`}
            pr={pr}
            showTargetBranch
            showMergeRisk
          />
        ))}
      </View>
    </View>
  );
}

/**
 * Horizontal rule + "New" pill spanning the row width. Drawn between the
 * last entry the user had seen on their previous visit and the first one
 * they haven't. Mirrors Slack / iMessage / Things' "unread divider"
 * idiom — a passive visual mark, not interactive (no tap-to-dismiss; it
 * disappears the next time the user scrolls past and unmounts the screen).
 */
function UnreadDivider() {
  return (
    <View className="flex-row items-center gap-2 px-4">
      <View className="flex-1 h-px bg-destructive/40" />
      <Text className="text-[10px] uppercase tracking-wider font-medium text-destructive">
        New
      </Text>
      <View className="flex-1 h-px bg-destructive/40" />
    </View>
  );
}

/**
 * Bottom offsets per stacking slot (see assignChipStackSlots) — the 44px
 * pitch RUYI-28 established: chip height ~28px + breathing room, so any
 * visible combination stays tappable. Only two slots since RUYI-101 moved
 * the "to top" chip to the top edge.
 */
const CHIP_SLOT_BOTTOM_CLASSES = ["bottom-3", "bottom-14"];

/**
 * Shared chip skin (RUYI-101). `bg-primary/85` is the translucency Owner
 * asked for: the text underneath stays legible through a still-visible
 * chip, while 85% keeps the chip's own label above the WCAG-AA contrast
 * the opaque version had (light: near-black at 85% over white; dark:
 * near-white at 85% over near-black — both keep the foreground token
 * readable). Pressing goes the OTHER way, to fully opaque `bg-primary`,
 * instead of the usual `active:opacity-80`: fading an already-translucent
 * chip on touch is exactly the "can't tell what I'm pressing" failure the
 * acceptance criteria call out.
 *
 * `py-1.5 px-3.5` (unchanged from RUYI-28) keeps the ~28px height and the
 * full-width tap target; translucency changes pixels, not hit-testing.
 */
const CHIP_BASE_CLASS =
  "absolute self-center px-3.5 py-1.5 rounded-full bg-primary/85 active:bg-primary flex-row items-center gap-1.5";

/** Shared chip shadow — system shadow, not Tailwind, so the chip stays
 *  readable against either light or dark timeline content beneath. */
const CHIP_SHADOW = {
  shadowColor: "#000",
  shadowOffset: { width: 0, height: 2 },
  shadowOpacity: 0.18,
  shadowRadius: 6,
  elevation: 4,
} as const;

/**
 * Floating "↓ N new" chip pinned above the composer area. Surfaces WS
 * arrivals the user can't currently see because they're scrolled up.
 * Tap → smooth scrollToEnd + reset counter. Reaching the bottom by hand
 * also clears it (see handleScroll above).
 *
 * Positioned absolute bottom-center inside the parent <View flex-1> wrap;
 * doesn't overlap content because the timeline's `contentContainer`
 * already has its own bottom padding for breathing room above the
 * composer hand-off. Its stacking slot comes from assignChipStackSlots
 * so the RUYI-81 TopChip never overlaps it.
 */
function NewCommentChip({
  count,
  onPress,
  slot,
}: {
  count: number;
  onPress: () => void;
  slot: number;
}) {
  const { t } = useT("issues");
  const { colorScheme } = useColorScheme();
  const fg = THEME[colorScheme].primaryForeground;
  return (
    <Pressable
      onPress={onPress}
      className={`${CHIP_BASE_CLASS} ${CHIP_SLOT_BOTTOM_CLASSES[slot]}`}
      accessibilityRole="button"
      accessibilityLabel={t(
        "mobile.comment.jump_new_a11y",
        "Jump to {{count}} new messages",
        { count },
      )}
      style={CHIP_SHADOW}
    >
      <Ionicons name="arrow-down" size={14} color={fg} />
      <Text className="text-xs font-semibold text-primary-foreground">
        {t("mobile.comment.new_count", "{{count}} new", { count })}
      </Text>
    </Pressable>
  );
}

/**
 * Independent "to bottom" chip (RUYI-28). Shown whenever the viewport is
 * more than 48px from the physical content end — including when there are
 * zero new messages (the user simply scrolled up through history). Tap →
 * scrollToEnd. Clears itself purely via geometry in handleScroll; never
 * touches newCount or the unread divider.
 *
 * Stacking slot comes from assignChipStackSlots so it never overlaps the
 * "N new" / "To top" chips when several are visible at once.
 */
function BottomChip({
  onPress,
  slot,
}: {
  onPress: () => void;
  slot: number;
}) {
  const { t } = useT("issues");
  const { colorScheme } = useColorScheme();
  const fg = THEME[colorScheme].primaryForeground;
  return (
    <Pressable
      onPress={onPress}
      className={`${CHIP_BASE_CLASS} ${CHIP_SLOT_BOTTOM_CLASSES[slot]}`}
      accessibilityRole="button"
      accessibilityLabel={t(
        "mobile.comment.jump_bottom_a11y",
        "Scroll to the end of the conversation",
      )}
      style={CHIP_SHADOW}
    >
      <Ionicons name="arrow-down-sharp" size={14} color={fg} />
      <Text className="text-xs font-semibold text-primary-foreground">
        {t("mobile.comment.jump_bottom", "To bottom")}
      </Text>
    </Pressable>
  );
}

/**
 * "To top" chip (RUYI-81, repositioned in RUYI-101) — same skin and
 * interaction as BottomChip, but anchored to the TOP edge of the list
 * area instead of the bottom stack: the jump target (the issue header
 * with title / status / assignee) is up there, and the direction of the
 * affordance should match the direction of the travel. It also empties
 * the bottom stack down to two chips so nothing crowds the composer.
 *
 * `top-3` is measured from the timeline wrapper, which already starts
 * BELOW the native Stack header — so the chip can never collide with the
 * status bar or the navigation bar; no extra safe-area inset needed.
 *
 * Shown when the viewport is more than 48px from the content START AND
 * the user has scrolled within the last 3s (computeJumpChipVisible).
 * Tap → scrollToOffset(0). Never touches newCount or the unread divider.
 */
function TopChip({ onPress }: { onPress: () => void }) {
  const { t } = useT("issues");
  const { colorScheme } = useColorScheme();
  const fg = THEME[colorScheme].primaryForeground;
  return (
    <Pressable
      onPress={onPress}
      className={`${CHIP_BASE_CLASS} top-3`}
      accessibilityRole="button"
      accessibilityLabel={t(
        "mobile.comment.jump_top_a11y",
        "Scroll to the start of the conversation",
      )}
      style={CHIP_SHADOW}
    >
      <Ionicons name="arrow-up-sharp" size={14} color={fg} />
      <Text className="text-xs font-semibold text-primary-foreground">
        {t("mobile.comment.jump_top", "To top")}
      </Text>
    </Pressable>
  );
}
