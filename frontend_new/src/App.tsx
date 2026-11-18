import {AppShell, Button, HStack, Heading, Icon, IconButton, Layout, LayoutContent, Text, VStack, VisuallyHidden} from '@astryxdesign/core';
import {useAppShellMobile} from '@astryxdesign/core/AppShell';
import {ChatComposerDrawer} from '@astryxdesign/core/Chat';
import {useResizable} from '@astryxdesign/core/Resizable';
import {pixel} from '@astryxdesign/core/Resizable/utils';
import {useToast} from '@astryxdesign/core/Toast';
import {colorVars, spacingVars} from '@astryxdesign/core/theme/tokens.stylex';
import * as stylex from '@stylexjs/stylex';
import {Fragment, Suspense, lazy, useCallback, useEffect, useMemo, useRef, useState, type ReactNode} from 'react';
import {type ActivityNotification, type NewActivityNotification, hasUnreadActivityError, isRunOutcomeUnknown, markActivityNotificationsRead, prependActivityNotification, runOutcomeUnknownNotification, unreadActivityNotificationCount} from './activity-notifications';
import {type RootLibraryAsset, type RunStreamReconnectState, type SessionPage, type SessionRunFailure, type SessionSnapshot, type WaitControlsState, type WebUiInteraction, type WebUiMessage, RunStartRejectedError, WaitRequestError, answerSessionRunInteraction, attachSessionRun, compactSession, extendSessionRunInteraction, fetchSession, fetchSessionHistory, fetchSessionMessage, fetchSessions, type ForkTarget, fetchServerInfo, fetchWorkspaces, type Workspace, forkSession, frontCompactSessionFromMessage, releaseSessionRunWait, resetSession, runStreamFailureTerminal, SettingsRequestError, steerSessionRun, stopSessionRun, streamSessionRun, updateSessionProfileModelDefault, writeSessionStateContext} from './api';import {type InteractionUiState, type MessageRecord, type RunInteractionState, type RunRetryState, type Session} from './app-types';
import {createCoalescedRefresh} from './coalesced-refresh';
import {type ColorScheme} from './color-scheme';
import {FrontCompactionIcon, ResetChatIcon, StateContextIcon} from './components/AppIcons';
import {CheckpointPanel} from './components/CheckpointPanel';
import {type ComposerInsertActions} from './components/ComposerPane';
import {DraftRequestDrawer} from './components/DraftRequestDrawer';
import {FoldedPane} from './components/FoldedPane';
import {LazyLoadBoundary} from './components/LazyLoadBoundary';
import {PaneColumn} from './components/PaneColumn';
import {ModelDrawer} from './components/ModelDrawer';
import {NotificationPanel} from './components/NotificationPanel';
import {PanesPanel} from './components/PanesPanel';
import {ProfileDrawer} from './components/ProfileDrawer';
import {RunSettingsPanel} from './components/RunSettingsPanel';
import {type QuoteAnchor, SelectionMenu} from './components/SelectionMenu';
import {SessionNavigation} from './components/SessionNavigation';
import {ProfileSearchPanel} from './components/ProfileSearchPanel';
import {StateContextDrawer} from './components/StateContextDrawer';
import {TokenRequestDialog} from './components/TokenRequestDialog';
import {isActiveTranscriptUserMessage} from './components/TranscriptRow';
import {ViewPane} from './components/ViewPane';
import {UsageDetailsDrawer} from './components/UsageDetailsDrawer';
import appConfig from './config.json' with {type: 'json'};
import {deepEqual} from './deepEqual';
import {COMPOSER_DESYNC_EVENT, type ComposerDesync, describeDesync, installDesyncWatch, shouldInstallDesyncWatch} from './desync-watch';
import {type DraftDecision} from './draft-answer';
import {EMPTY_HISTORY_BLOCKS, type HistoryBlocks, forgetHistoryBlock, forgetHistoryBlocks, historyBlockFor, putHistoryBlock} from './history-blocks';
import {type HookReport, hookReportNotification} from './hook-report-view';
import {type AttachedFile, type AttachedImage, buildRunInput, userMessageImages} from './image-attachments';
import {effectiveWorkspace, isWorkspaceLayout, libraryWorkspace, workspacesOf} from './workspaces';
import {forkProfileName, forkSessionRef, isForkableProfile, sessionIdOf, sessionRefInRootOf, setForkProfileNameMax} from './session-fork';
import {ForkDialog, type ForkDialogAnswer, type ForkDialogRequest} from './components/ForkDialog';
import type {RowMenuTarget} from './components/RowContextMenu';
import {type InteractionEnd, interactionEndNotice} from './interaction-end';
import {type LeftPanelId, leftPanelAfterToggle} from './left-panel';
import {modelFaultOf, modelOptionsForSession, defaultEffortFor, formatRunModel, modelDefaultIfMatch, resolveRunModelChoice, runModelBlock, type RunModelChoice} from './model-selection';
import {NO_PANE_DRAWERS, closePaneDrawer, hasPaneDrawer, openPaneDrawer, paneDrawerPressOpens, togglePaneDrawer, type PaneDrawerSet} from './pane-drawers';
import {canOpenPane, closePane, ensurePane, focusPane, paneCapacity, parsePaneState, prunePanes, replaceFocusedPane, replacePaneView, type PaneState} from './pane-layout';
import {allProfileRows, hasProfileToSwitchTo, type ProfileSourceRow} from './profile-rows';
import {paneAfterStep, paneShortcutFor} from './pane-shortcuts';
import {fitPaneWidths} from './pane-fold';
import {movePaneBoundary} from './pane-resize';
import {paneTitleText} from './pane-title';
import {useElementWidth} from './use-element-width';
import {type ProviderRetryWait} from './provider-retry-view';
import {type ConversationPanelId} from './right-panel';
import {selectionQuoteTarget} from './selection-target';
import {sessionFromSnapshot} from './session-mapping';
import {isSessionRunning, sessionUiStateForRun, withSnapshotRun} from './session-run-status';
import {type PinnedView, type SessionListRow, activeKeyAfterPrune, isPinnedViewKey, nextRecentViewKeys, profileLabel, profileOfViewKey, prunePinnedViews, restoreViews, retainedPinnedViewKeys, rowProfileMessageCaller, rowRunStatus, sessionListGroups, sessionRefOfViewKey, setGroupCollapsed, viewKey, viewLabel, withPaneViewKeys} from './session-views';
import {builtInSlashCommands, type SlashCommandName} from './slash-commands';
import {stopRunAfterConfirmation} from './stop-run';
import {readCollapsedGroups, readStoredPanes, readStoredViews, writeCollapsedGroups, writeStoredPanes, writeStoredViews} from './stored-views';
import {
  absenceConfirmsEstablishedRun,
  captureEstablishedRun,
  createTranscriptLifecycle,
  currentViewOperationOwner,
  drainRequestedTranscripts,
  executeTranscriptSnapshot,
  noteDetachedRunTerminal,
  planQuietStreamTerminals,
  planServerEndConfirmations,
  runOwnedViewOperation,
  settleRunCleanup,
  settledSubmitServerEnded,
  type ListWriteGuard,
  type TranscriptLifecycle,
} from './transcript-lifecycle';
import {
  applyPendingPresentationOp,
  createPendingInputAction,
  createPublicationDecision,
  pendingAnchorFor,
  pendingDispositionNotice,
  sendOwnedSteer,
  EMPTY_PENDING_PRESENTATION,
  type PendingPresentationState,
} from './pending-input-integration';
import type {PendingInputDisposition} from './pending-run-inputs';
import {
  applyAssistantPresentationOp,
  applyLifecycleOpToAssistant,
  EMPTY_ASSISTANT_PRESENTATION,
  type AssistantPresentationOp,
  type AssistantPresentationState,
} from './assistant-presentation';
import type {RunTerminalOutcome, SnapshotRequestTicket} from './transcript-snapshot-state';
import {removeViewKeys, removedViewKeys} from './view-cache';
import {canAttachRunToView, recordOwnedRunTurn, updateViewState} from './view-state';
import {
  applyWaitControlsToBoxState,
  closeWaitBoxState,
  completeWaitReleaseInBoxState,
  completeWaitSteerInBoxState,
  createWaitReleaseRequestId,
  failWaitReleaseInBoxState,
  openWaitBoxForCall,
  resolveActiveWaitForBox,
  settleWaitBoxOnRunEnd,
  validateWaitReleaseMessage,
  type AsyncWaitReleaseRecord,
  type WaitBoxViewState,
  type WaitPanelView,
} from './wait-controls';

const styles = stylex.create({
  shell: {
    position: 'relative',
    height: '100%',
    minHeight: 0,
    minWidth: 0,
    backgroundColor: colorVars['--color-background-body'],
  },
  singleLine: {
    display: 'block',
    minWidth: 0,
    maxWidth: '100%',
    overflow: 'hidden',
    textOverflow: 'ellipsis',
    whiteSpace: 'nowrap',
  },
  chat: {
    height: '100%',
    minHeight: 0,
    minWidth: 0,
  },
  conversationFrame: {
    height: '100%',
    minHeight: 0,
    minWidth: 0,
  },
  conversationLane: {
    height: '100%',
    minHeight: 0,
    minWidth: 0,
    // The old visual header used to separate the transcript from the window
    // edge; now that it is gone this keeps the first row off the top edge.
    paddingBlockStart: spacingVars['--spacing-4'],
  },
  composerResizeHandle: {
    alignSelf: 'stretch',
    height: 'auto',
  },
  // The assistant name row carries a negative block margin of its own, so the
  // bubble contributes the rest of the gap between the identity row and the
  // message body.
  assistantBubble: {
    marginBlockStart: spacingVars['--spacing-4'],
  },
});

const LIVE_SESSION_ID = appConfig.live_session_id;

/**
 * The rows this page opens with: the profile rows pinned last time, else the
 * configured seed, with the selection falling back to the live session — which
 * is what the app opened before a session could be viewed per profile.
 */
const INITIAL_VIEWS = restoreViews({
  stored: readStoredViews(appConfig.session_views_storage_key),
  seed: appConfig.session_views,
  liveSessionId: LIVE_SESSION_ID,
});

/**
 * The arrangement this page opens with: the panes it left behind, and the single
 * configured view when it has none. A restored profile pane pins its row, so the
 * two storages cannot disagree and the first refresh keeps the pane.
 */
const INITIAL_PANES = parsePaneState(
  readStoredPanes(appConfig.conversation_panes_storage_key),
  INITIAL_VIEWS.activeViewKey,
  appConfig.conversation_panes_max,
);

function messageTime(): string {
  return new Date().toLocaleTimeString([], {
    hour: 'numeric',
    minute: '2-digit',
  });
}

const CatalogEditorDialog = lazy(() =>
  import('./components/CatalogEditorDialog').then(module => ({default: module.CatalogEditorDialog})),
);

/**
 * The commands a pane's composer controls issue. Each one belongs to a pane and
 * runs against it directly: a drawer never has to wait for that pane to hold
 * focus first.
 */
type PaneCommandKind =
  | 'profile'
  | 'model'
  | 'usage'
  | 'stateContext'
  | 'conversationActions'
  | 'compact';

/**
 * What a destructive composer command needs to act on one pane: its own view,
 * session reference, profile and record, so two panes cannot reset or compact
 * each other's conversation.
 */
type PaneActionTarget = {
  viewKey: string;
  sessionRef: string | undefined;
  profile: string | undefined;
  title: string;
  session: Session;
  isLive: boolean;
  isRunning: boolean;
};

/**
 * Reports the shell's own breakpoint up to App.
 *
 * AppShell provides the mobile context to its children, so only a component
 * rendered *inside* the shell can read it; App needs the same answer to show one
 * conversation at a time on a phone.
 */
function MobileBreakpointReporter({onBreakpoint}: {onBreakpoint: (isMobile: boolean) => void}) {
  const {isMobile} = useAppShellMobile();
  useEffect(() => {
    onBreakpoint(isMobile);
  }, [isMobile, onBreakpoint]);
  return null;
}

function App({
  colorScheme,
  onToggleColorScheme,
}: {
  colorScheme: ColorScheme;
  onToggleColorScheme: () => void;
}) {
  const showToast = useToast();
  // Below the shell's breakpoint only one conversation fits on screen.
  const [isMobile, setIsMobile] = useState(false);
  const showToastRef = useRef(showToast);
  useEffect(() => {
    showToastRef.current = showToast;
  }, [showToast]);
  // The fork name limit is the server's (server.fork_name_max_bytes); until it answers, or
  // with a server older than GET /api/server, config.json's copy stands.
  useEffect(() => {
    const controller = new AbortController();
    fetchServerInfo(controller.signal).then(info => setForkProfileNameMax(info.forkNameMaxBytes), () => undefined);
    return () => controller.abort();
  }, []);
  // The workspaces the server lists (workspace layout only; an old layout answers none). Until
  // the list is read, and after a failed read, the catalog is not targeted at all: a request
  // without a workspace would go to the server's start workspace without saying so.
  const [workspaceList, setWorkspaceList] = useState<{workspaces: Workspace[]; isReady: boolean; error: string | null}>(
    {workspaces: [], isReady: false, error: null},
  );
  const loadWorkspaces = useCallback((signal?: AbortSignal) => {
    fetchWorkspaces(signal).then(
      workspaces => setWorkspaceList({workspaces, isReady: true, error: null}),
      (caught: unknown) => {
        if (signal?.aborted) return;
        setWorkspaceList(current => ({...current, isReady: false, error: caught instanceof Error ? caught.message : String(caught)}));
      },
    );
  }, []);
  useEffect(() => {
    const controller = new AbortController();
    loadWorkspaces(controller.signal);
    return () => controller.abort();
  }, [loadWorkspaces]);
  const [sessions, setSessions] = useState<Session[]>([]);
  // The configured live session is a preference, not a row: the sidebar lists
  // whatever the backend reports, and this id is only used to choose which of
  // those live sessions to open on.
  // The rows this client pinned to a session, and the view on screen. A pinned
  // row is a conversation of its own, so switching between rows never disturbs
  // the transcript or the run of the one left behind.
  const [pinnedViews, setPinnedViews] = useState<PinnedView[]>(INITIAL_VIEWS.views);
  /**
   * The panes on screen: up to `conversation_panes_max` views, and the focused
   * one. One pane is today's behaviour; the arrangement is the user's own and
   * outlives a reload.
   */
  const [panes, setPanes] = useState<PaneState>(INITIAL_PANES);
  /** The panes on screen for work that runs outside a render, like the loader. */
  const paneKeysRef = useRef<readonly string[]>(panes.keys);
  if (paneKeysRef.current !== panes.keys) {
    paneKeysRef.current = panes.keys;
  }
  /** The pane the user works in: it owns the composer and the destructive actions. */
  const activeViewKey = panes.focusedKey;
  /**
   * Choosing a view in the list swaps it into the focused pane. The setter keeps
   * the state-setter shape `setActiveViewKey` had, including the updater form.
   */
  const setActiveViewKey = useCallback((update: string | ((current: string) => string)) => {
    setPanes(current => {
      const next = typeof update === 'function' ? update(current.focusedKey) : update;
      return replaceFocusedPane(current, next);
    });
  }, []);
  const activeSessionId = sessionRefOfViewKey(activeViewKey);
  const activeProfile = profileOfViewKey(activeViewKey);
  const isPinnedView = isPinnedViewKey(activeViewKey);
  const recentPinnedViewKeysRef = useRef<string[]>([]);
  const previousViewKeysRef = useRef<Set<string> | null>(null);
  if (previousViewKeysRef.current === null) {
    previousViewKeysRef.current = new Set([
      ...INITIAL_VIEWS.views.map(view => viewKey(view.sessionRef, view.profile)),
      INITIAL_VIEWS.activeViewKey,
    ]);
  }
  const [isModelDefaultUpdating, setIsModelDefaultUpdating] = useState(false);
  // A restored arrangement is the user's own: the "open the configured session"
  // preference only applies to a page that starts from nothing.
  const hasChosenSessionRef = useRef(INITIAL_VIEWS.restored);
  /**
   * Whether a session list has actually arrived from the server.
   *
   * Until it has, there are no rows at all: judging a restored tab against an
   * empty list would drop it — and that loss persisted.
   */
  const hasLoadedSessionsRef = useRef(false);
  const [threads, setThreads] = useState<Record<string, MessageRecord[]>>({});
  // The published threads, read only to anchor a new local action next to the rows it was sent after.
  const threadsRef = useRef(threads);
  threadsRef.current = threads;
  // Local initiating/steering actions not yet in a canonical snapshot, per view. The lifecycle owns their
  // bookkeeping and sends every change here; they are merged with the threads only when rendered.
  const [pendingInputPresentation, setPendingInputPresentation] =
    useState<PendingPresentationState>(EMPTY_PENDING_PRESENTATION);

  /**
   * Turns a compaction removed, folded from the backup. They are static between
   * compactions, so a block is fetched once per identity the snapshot hands out
   * — a committed step re-sends the live tail, not the history. One block per
   * view: leaving a row must not take that row's history with it.
   */
  const [historyBlocks, setHistoryBlocks] =
    useState<HistoryBlocks<MessageRecord>>(EMPTY_HISTORY_BLOCKS);
  const historyBlocksRef = useRef<HistoryBlocks<MessageRecord>>(EMPTY_HISTORY_BLOCKS);
  const updateHistoryBlocks = useCallback(
    (update: (blocks: HistoryBlocks<MessageRecord>) => HistoryBlocks<MessageRecord>) => {
      const next = update(historyBlocksRef.current);
      if (next === historyBlocksRef.current) {
        return;
      }
      historyBlocksRef.current = next;
      setHistoryBlocks(next);
    },
    [],
  );
  const [isProfileEditorOpen, setIsProfileEditorOpen] = useState(false);
  const [hasOpenedProfileEditor, setHasOpenedProfileEditor] = useState(false);
  // The inspector and the prompt library belong to a conversation, so each pane
  // starts with the configured one instead of a shared panel showing it.
  const initialPanePanel: ConversationPanelId | null =
    appConfig.show_inspector_by_default
      ? 'inspector'
      : appConfig.show_prompt_library_by_default ? 'prompts' : null;
  // The Jad README stands in for the transcript until a row is chosen.
  const [isReadmeShown, setIsReadmeShown] = useState(appConfig.start_with_readme);
  const showReadme = useCallback(() => setIsReadmeShown(true), []);
  // One left slot, several datasets: session search, the running configuration
  // and the two activity panels that used to claim the app's right edge. Nothing
  // the left footer opens floats on the far side of the app, and two panels
  // never stack on one edge.
  const [leftPanel, setLeftPanel] = useState<LeftPanelId | null>(null);
  const leftPanelRef = useRef<LeftPanelId | null>(leftPanel);
  const [runningViewKeys, setRunningViewKeys] = useState<ReadonlySet<string>>(
    new Set(),
  );
  const [compactingSessionRef, setCompactingSessionRef] = useState<string | null>(null);
  const [resettingViewKey, setResettingViewKey] = useState<string | null>(null);
  // One error per view: two panes can each show their own reset confirmation.
  const [resetErrorByView, setResetErrorByView] = useState<Record<string, string>>({});
  // The delete-run workflow is armed in one pane at a time: it puts that pane's
  // transcript into selection mode, so the target is a single record carrying
  // the view it belongs to.
  const [frontCompactionInfoViewKey, setFrontCompactionInfoViewKey] = useState<string | null>(null);
  const [frontCompactionModeViewKey, setFrontCompactionModeViewKey] = useState<string | null>(null);
  const [frontCompactionTarget, setFrontCompactionTarget] = useState<{
    viewKey: string;
    message: MessageRecord;
  } | null>(null);
  const [frontCompactionError, setFrontCompactionError] = useState<string | null>(null);
  const [frontCompactingViewKey, setFrontCompactingViewKey] = useState<string | null>(null);
  const [notifications, setNotifications] = useState<ActivityNotification[]>([]);
  const notificationSequenceRef = useRef(0);
  /**
   * Every control that shows a panel in the left window hands it the view it
   * wants. The same item closes the window it already holds, another item hands
   * the window over, and opening the activity list marks it read.
   */
  const selectLeftPanel = useCallback((panel: LeftPanelId) => {
    const nextPanel = leftPanelAfterToggle(leftPanelRef.current, panel);
    leftPanelRef.current = nextPanel;
    setLeftPanel(nextPanel);
    if (nextPanel === 'notifications') {
      setNotifications(current => markActivityNotificationsRead(current));
    }
  }, []);
  /** Closing is not a toggle: the window is already gone when its own close button runs. */
  const closeLeftPanel = useCallback(() => {
    leftPanelRef.current = null;
    setLeftPanel(null);
  }, []);
  // The toast action is open-only, so a live event can never close the panel it
  // was announcing.
  const openNotifications = useCallback(() => {
    leftPanelRef.current = 'notifications';
    setLeftPanel('notifications');
    setNotifications(current => markActivityNotificationsRead(current));
  }, []);
  const recordNotification = useCallback((details: NewActivityNotification) => {
    const createdAt = Date.now();
    const id = `notification-${createdAt}-${++notificationSequenceRef.current}`;
    const notification: ActivityNotification = {
      ...details,
      id,
      createdAt,
      isRead: leftPanelRef.current === 'notifications',
    };
    setNotifications(current =>
      prependActivityNotification(current, notification, appConfig.notification_history_limit),
    );
    const isError = details.kind === 'error';
    let dismissToast: (() => void) | undefined;
    dismissToast = showToastRef.current({
      body: isError ? details.title : details.message,
      type: details.kind,
      uniqueID: id,
      ...(isError ? {
        isAutoHide: false,
        endContent: (
          <Button
            label="Review activity"
            variant="ghost"
            size="sm"
            onClick={() => {
              openNotifications();
              dismissToast?.();
            }}
          />
        ),
      } : {}),
    });
  }, [openNotifications]);
  // A local action the server reports dropped or unsaved; the overlay is already gone.
  const presentPendingDispositions = useCallback((
    viewKey: string,
    sessionTitle: string,
    dispositions: readonly PendingInputDisposition[],
  ) => {
    for (const disposition of dispositions) {
      const notice = pendingDispositionNotice(disposition);
      if (notice !== undefined) {
        recordNotification({sessionId: viewKey, sessionTitle, kind: 'error', ...notice});
      }
    }
  }, [recordNotification]);
  // Which panes are showing which composer drawer. Every drawer belongs to the
  // pane that opened it, so these are sets of view keys: opening one in pane 1
  // must not close the drawer pane 2 opened, and a drawer must stay put when
  // focus moves.
  const [usageDrawers, setUsageDrawers] = useState<PaneDrawerSet>(NO_PANE_DRAWERS);
  const [modelDrawers, setModelDrawers] = useState<PaneDrawerSet>(NO_PANE_DRAWERS);
  const [profileDrawers, setProfileDrawers] = useState<PaneDrawerSet>(NO_PANE_DRAWERS);
  const [stateContextDrawers, setStateContextDrawers] = useState<PaneDrawerSet>(NO_PANE_DRAWERS);
  const [actionsDrawers, setActionsDrawers] = useState<PaneDrawerSet>(NO_PANE_DRAWERS);
  const [resetDrawers, setResetDrawers] = useState<PaneDrawerSet>(NO_PANE_DRAWERS);
  /** Closes every drawer one pane opened, leaving the other panes' drawers alone. */
  const closePaneDrawersFor = useCallback((viewKey: string) => {
    setUsageDrawers(current => closePaneDrawer(current, viewKey));
    setModelDrawers(current => closePaneDrawer(current, viewKey));
    setProfileDrawers(current => closePaneDrawer(current, viewKey));
    setStateContextDrawers(current => closePaneDrawer(current, viewKey));
    setActionsDrawers(current => closePaneDrawer(current, viewKey));
    setResetDrawers(current => closePaneDrawer(current, viewKey));
  }, []);
  /**
   * Whether this pane shows any of its destructive drawers: the actions row, the
   * reset confirmation, or the delete-run workflow. They share one trigger, so
   * pressing it has to collapse whichever of them is showing.
   */
  const hasDestructiveDrawer = useCallback((viewKey: string): boolean =>
    hasPaneDrawer(actionsDrawers, viewKey) ||
    hasPaneDrawer(resetDrawers, viewKey) ||
    frontCompactionInfoViewKey === viewKey ||
    frontCompactionModeViewKey === viewKey ||
    frontCompactionTarget?.viewKey === viewKey,
  [actionsDrawers, resetDrawers, frontCompactionInfoViewKey, frontCompactionModeViewKey, frontCompactionTarget]);
  /** Clears this pane's drawers and the destructive workflow state behind them. */
  const closeDestructiveDrawersFor = useCallback((viewKey: string) => {
    closePaneDrawersFor(viewKey);
    setFrontCompactionInfoViewKey(null);
    setFrontCompactionModeViewKey(null);
    setFrontCompactionTarget(null);
    setFrontCompactionError(null);
  }, [closePaneDrawersFor]);
  /**
   * The state-context trigger: shows its drawer, or collapses it on a second
   * press. Either way this pane's other drawers close, and no other pane's do.
   */
  const pressStateContextDrawer = (viewKey: string): void => {
    const shouldOpen = paneDrawerPressOpens(stateContextDrawers, viewKey);
    closeDestructiveDrawersFor(viewKey);
    if (shouldOpen) {
      setStateContextDrawers(current => openPaneDrawer(current, viewKey));
    }
  };
  /**
   * The reset trigger: shows the confirmation, or collapses it on a second press.
   * It is reached from the actions row and from `/reset`.
   */
  const pressResetDrawer = (viewKey: string): void => {
    const shouldOpen = paneDrawerPressOpens(resetDrawers, viewKey);
    closeDestructiveDrawersFor(viewKey);
    if (shouldOpen) {
      setResetDrawers(current => openPaneDrawer(current, viewKey));
    }
  };
  /**
   * The actions trigger: shows the actions row, or collapses whatever destructive
   * drawer this pane is showing — a second press must close, not swap the reset
   * confirmation back for the actions row.
   */
  const pressConversationActionsDrawer = (viewKey: string): void => {
    const shouldOpen = !hasDestructiveDrawer(viewKey);
    closeDestructiveDrawersFor(viewKey);
    if (shouldOpen) {
      setActionsDrawers(current => openPaneDrawer(current, viewKey));
    }
  };
  // Each view's owned live assistant presentation. It outlives the run's controller until a canonical
  // snapshot takes over (`assistant-presentation.ts`); the lifecycle's attempt/clear ops own its lifetime.
  const [assistantPresentationByView, setAssistantPresentationByView] =
    useState<AssistantPresentationState>(EMPTY_ASSISTANT_PRESENTATION);
  const assistantPresentationRef = useRef(assistantPresentationByView);
  assistantPresentationRef.current = assistantPresentationByView;
  const presentAssistant = useCallback((op: AssistantPresentationOp) => {
    setAssistantPresentationByView(current => applyAssistantPresentationOp(current, op));
  }, []);
  const [runInteractionStatesByView, setRunInteractionStatesByView] =
    useState<Record<string, RunInteractionState>>({});
  // The provider retry each view's run is waiting on; absent when it is not waiting.
  const [runRetriesByView, setRunRetriesByView] =
    useState<Record<string, RunRetryState>>({});
  // The reconnect each view's run stream is in; absent while the stream is up.
  const [runReconnectsByView, setRunReconnectsByView] =
    useState<Record<string, RunStreamReconnectState>>({});
  const [interactionUiByView, setInteractionUiByView] =
    useState<Record<string, InteractionUiState>>({});
  const [waitControlsByView, setWaitControlsByView] =
    useState<Record<string, WaitControlsState>>({});
  const [waitBoxByView, setWaitBoxByView] =
    useState<Record<string, WaitBoxViewState>>({});
  const waitControlsByViewRef = useRef(waitControlsByView);
  waitControlsByViewRef.current = waitControlsByView;
  const waitBoxByViewRef = useRef(waitBoxByView);
  waitBoxByViewRef.current = waitBoxByView;
  const releasingWaitRefs = useRef(new Set<string>());
  const updateInteractionUiForView = useCallback((
    viewKey: string,
    update: (current: InteractionUiState) => InteractionUiState,
  ) => {
    setInteractionUiByView(current => updateViewState(current, viewKey, previous => {
      const next = update(previous ?? {});
      return next.answeringInteractionId === undefined &&
        next.extendingInteractionId === undefined && next.error === undefined
        ? undefined
        : next;
    }));
  }, []);
  // The lane renders inside the conversation frame, never wider than it, so the
  // frame's measured width is the lane's real ceiling. Without it a saved width
  // larger than the window stays in the region: the border is drawn clamped, a
  // drag spends its first pixels shrinking the invisible excess, and the border
  // does not move. Zero before the first measurement, which keeps the configured
  // maximum until there is a real one.
  const [conversationFrameRef, conversationFramePx] = useElementWidth();
  const laneMaxPx =
    conversationFramePx > 0
      ? Math.max(
          appConfig.conversation_lane_min_size,
          conversationFramePx - 2 * appConfig.conversation_lane_grab_size,
        )
      : appConfig.conversation_lane_max_size;
  const conversation = useResizable({
    defaultSize: pixel(appConfig.conversation_lane_default_size),
    minSize: pixel(appConfig.conversation_lane_min_size),
    maxSize: pixel(laneMaxPx),
    direction: 'horizontal',
    autoSaveId: 'jad-conversation-width',
  });
  // The narrower region for the side panels: session search, the run settings
  // and the two activity panels all share the left window, so the width the user
  // dragged is the width each of them opens at.
  const leftPanelRegion = useResizable({
    defaultSize: pixel(appConfig.left_panel_default_size),
    minSize: pixel(appConfig.left_panel_min_size),
    maxSize: pixel(appConfig.left_panel_max_size),
    direction: 'horizontal',
    autoSaveId: 'jad-prompt-library',
  });

  // Filled by each ComposerPane, which owns its drafts. Views outside a composer
  // write through that pane's own handle, so a prompt taken from one pane's
  // library lands in that pane's composer and not in whichever pane is focused.
  const insertIntoComposerByViewRef = useRef(new Map<string, ComposerInsertActions>());
  const insertIntoComposerFor = useCallback((viewKey: string) => (
    insertIntoComposerByViewRef.current.get(viewKey) ?? null
  ), []);
  // Text waiting for a composer that is not mounted yet: the question a fork leaves for the
  // new session is put in its draft once that view's composer registers.
  const pendingComposerTextRef = useRef(new Map<string, string>());
  const registerComposerInsert = useCallback((viewKey: string, insert: ComposerInsertActions | null) => {
    if (insert === null) {
      insertIntoComposerByViewRef.current.delete(viewKey);
      return;
    }
    insertIntoComposerByViewRef.current.set(viewKey, insert);
    const pending = pendingComposerTextRef.current.get(viewKey);
    if (pending !== undefined) {
      pendingComposerTextRef.current.delete(viewKey);
      insert.text(pending);
    }
  }, []);
  const usePrompt = useCallback((viewKey: string, prompt: RootLibraryAsset) => {
    insertIntoComposerFor(viewKey)?.prompt(prompt.content, prompt.name);
  }, [insertIntoComposerFor]);
  const useTemplate = useCallback((viewKey: string, template: RootLibraryAsset) => {
    insertIntoComposerFor(viewKey)?.text(template.content);
  }, [insertIntoComposerFor]);
  const useSkill = useCallback((viewKey: string, skill: RootLibraryAsset) => {
    insertIntoComposerFor(viewKey)?.skill(skill.content, skill.name);
  }, [insertIntoComposerFor]);
  /**
   * The quote action for a selection in the conversation: the draft it would
   * insert, and where its menu belongs on screen.
   */
  const [quoteTarget, setQuoteTarget] = useState<{
    draft: string;
    anchor: QuoteAnchor;
  } | null>(null);
  const dismissQuote = useCallback(() => setQuoteTarget(null), []);
  const quoteSelectionIntoComposer = useCallback(() => {
    if (quoteTarget !== null) {
      insertIntoComposerFor(activeViewKey)?.text(quoteTarget.draft);
    }
    setQuoteTarget(null);
  }, [quoteTarget, insertIntoComposerFor, activeViewKey]);
  useEffect(() => {
    if (!appConfig.selection_quote_enabled) {
      return;
    }
    // A double or triple click finishes selecting after its mouseup, so the
    // selection is read once the event has been handled.
    let pendingRead: number | undefined;
    const readSelection = () => {
      window.clearTimeout(pendingRead);
      pendingRead = window.setTimeout(() => setQuoteTarget(selectionQuoteTarget()), 0);
    };
    // A selection is made with the pointer or with the keyboard, so both ends
    // of the gesture are watched.
    document.addEventListener('mouseup', readSelection);
    document.addEventListener('keyup', readSelection);
    /*
     * Scrolling moves the text out from under the menu, and a live run re-pins
     * the transcript on every token, so clearing on scroll would drop the menu
     * the moment it appeared. The selection itself survives a scroll, so the
     * menu is re-measured against it instead — and only while there is one to
     * move.
     */
    const handleScroll = () =>
      setQuoteTarget(current => (current === null ? current : selectionQuoteTarget()));
    window.addEventListener('scroll', handleScroll, true);
    return () => {
      window.clearTimeout(pendingRead);
      document.removeEventListener('mouseup', readSelection);
      document.removeEventListener('keyup', readSelection);
      window.removeEventListener('scroll', handleScroll, true);
    };
  }, []);
  // Switching rows changes what is on screen, and a menu kept from the previous
  // row would insert text the user is no longer looking at.
  useEffect(() => {
    setQuoteTarget(null);
  }, [activeViewKey]);
  const runAbortRefs = useRef(new Map<string, AbortController>());
  const stopPendingViewKeysRef = useRef(new Set<string>());
  /** Interaction work is keyed by view so another profile can answer independently. */
  const answeringInteractionRefs = useRef(new Map<string, string>());
  const extendingInteractionRefs = useRef(new Map<string, string>());
  /**
   * Questions this tab sent an answer for, and views where this tab asked for the stop.
   * They outlive the request on purpose: the stream's end event can arrive after the
   * POST resolved, and a tab must not announce its own answer as another window's.
   */
  const answeredHereRefs = useRef(new Set<string>());
  const stoppedHereViewKeysRef = useRef(new Set<string>());
  const activeRunViewKeysRef = useRef(new Set<string>());
  const attachedRunViewKeysRef = useRef(new Set<string>());
  // The turn and stream attachment each belong to a specific profile view.
  const attachedTurnRefs = useRef(new Map<string, string>());
  const activeRunTurnRefs = useRef(new Map<string, string>());
  const setRunRunningForView = useCallback((viewKey: string, running: boolean) => {
    // A local run edits the thread ahead of the server, so the view's etag no
    // longer describes it; on exit only drop when an unacknowledged frontier remains.
    if (running || transcriptLifecycleRef.current?.needsUnconditional(viewKey)) {
      snapshotEtagsRef.current.delete(viewKey);
    }
    if (running) {
      activeRunViewKeysRef.current.add(viewKey);
    } else {
      activeRunViewKeysRef.current.delete(viewKey);
    }
    setRunningViewKeys(current => {
      if (current.has(viewKey) === running) return current;
      const next = new Set(current);
      if (running) next.add(viewKey);
      else next.delete(viewKey);
      return next;
    });
  }, []);
  const recordRunStarted = useCallback((viewKey: string, turnId: string) => {
    // The next poll that reports a non-running state clears the attached turn
    // (see the attach effect).
    recordOwnedRunTurn(activeRunTurnRefs.current, attachedTurnRefs.current, viewKey, turnId);
    setRunInteractionStatesByView(current => updateViewState(current, viewKey, existing =>
      existing?.turnId === turnId
        ? existing
        : {viewKey, turnId, pending: undefined, received: false},
    ));
  }, []);
  const recordRunInteraction = useCallback((
    viewKey: string,
    turnId: string,
    pending: WebUiInteraction | undefined,
  ) => {
    if (activeRunTurnRefs.current.get(viewKey) !== turnId) return;
    setRunInteractionStatesByView(current => updateViewState(current, viewKey, () => ({
      viewKey,
      turnId,
      pending,
      received: true,
    })));
  }, []);
  const recordRunRetry = useCallback((
    viewKey: string,
    turnId: string,
    wait: ProviderRetryWait | undefined,
  ) => {
    if (activeRunTurnRefs.current.get(viewKey) !== turnId) return;
    setRunRetriesByView(current => updateViewState(current, viewKey, () =>
      wait === undefined ? undefined : {turnId, wait},
    ));
  }, []);
  /**
   * Tells this tab why a question left the run, unless this tab caused it. The server
   * sends the reason once, on the event that clears the question, so there is nothing
   * to look up later; a tab that attaches afterwards is told only that nothing waits.
   */
  const recordInteractionEnd = useCallback((
    viewKey: string,
    sessionTitle: string,
    turnId: string,
    end: InteractionEnd,
  ) => {
    if (activeRunTurnRefs.current.get(viewKey) !== turnId) return;
    const answeredHere = answeredHereRefs.current.delete(end.interactionId);
    const notice = interactionEndNotice(end, {
      answeredHere,
      stoppedHere: stoppedHereViewKeysRef.current.has(viewKey),
    });
    if (notice === undefined) return;
    recordNotification({
      sessionId: viewKey,
      sessionTitle,
      kind: 'info',
      title: notice.title,
      message: notice.message,
    });
  }, [recordNotification]);
  const recordHookReport = useCallback((
    viewKey: string,
    sessionTitle: string,
    turnId: string,
    report: HookReport,
  ) => {
    if (activeRunTurnRefs.current.get(viewKey) !== turnId) return;
    recordNotification(hookReportNotification(viewKey, sessionTitle, report));
  }, [recordNotification]);
  const recordRunReconnect = useCallback((
    viewKey: string,
    controller: AbortController,
    state: RunStreamReconnectState | undefined,
  ) => {
    // A stale run's reconnect must not paint a notice over a newer run of the view.
    if (runAbortRefs.current.get(viewKey) !== controller) return;
    setRunReconnectsByView(current => updateViewState(current, viewKey, () => state));
  }, []);
  const clearRunInteraction = useCallback((viewKey: string, turnId?: string) => {
    const activeTurnId = activeRunTurnRefs.current.get(viewKey);
    if (turnId !== undefined && activeTurnId !== undefined && activeTurnId !== turnId) return;
    activeRunTurnRefs.current.delete(viewKey);
    setRunReconnectsByView(current => updateViewState(current, viewKey, () => undefined));
    // A run that is no longer ours cannot still be waiting on the provider.
    setRunRetriesByView(current => updateViewState(current, viewKey, () => undefined));
    setRunInteractionStatesByView(current => updateViewState(current, viewKey, state =>
      state !== undefined && turnId !== undefined && state.turnId !== turnId
        ? state
        : undefined,
    ));
  }, []);
  const clearInteractionUiForView = useCallback((viewKey: string) => {
    answeringInteractionRefs.current.delete(viewKey);
    extendingInteractionRefs.current.delete(viewKey);
    stoppedHereViewKeysRef.current.delete(viewKey);
    setInteractionUiByView(current => updateViewState(current, viewKey, () => undefined));
  }, []);
  const recordWaitControls = useCallback((
    viewKey: string,
    turnId: string,
    state: WaitControlsState,
  ) => {
    if (activeRunTurnRefs.current.get(viewKey) !== turnId) return;
    setWaitControlsByView(current => updateViewState(current, viewKey, existing => {
      if (existing !== undefined && existing.turn_id === state.turn_id && state.seq < existing.seq) {
        return existing;
      }
      return state;
    }));
    setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
      applyWaitControlsToBoxState(existing, state),
    ));
  }, []);
  const clearWaitControlsForView = useCallback((
    viewKey: string,
    opts?: {resetBox?: boolean; finalReplyText?: string},
  ) => {
    setWaitControlsByView(current => updateViewState(current, viewKey, () => undefined));
    if (opts?.resetBox) {
      releasingWaitRefs.current.delete(viewKey);
      setWaitBoxByView(current => updateViewState(current, viewKey, () => undefined));
      return;
    }
    setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
      settleWaitBoxOnRunEnd(existing, opts?.finalReplyText),
    ));
  }, []);
  const openWaitBox = useCallback((
    viewKey: string,
    callId: string,
    selectedMessages?: string,
    release?: AsyncWaitReleaseRecord,
  ) => {
    setWaitBoxByView(current => updateViewState(current, viewKey, existing => openWaitBoxForCall(
      existing,
      callId,
      waitControlsByViewRef.current[viewKey],
      selectedMessages,
      release,
    )));
  }, []);
  const closeWaitBox = useCallback((viewKey: string) => {
    setWaitBoxByView(current => updateViewState(current, viewKey, closeWaitBoxState));
  }, []);
  const setWaitBoxDraft = useCallback((viewKey: string, draft: string) => {
    setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
      existing === undefined ? undefined : {...existing, draft, error: null},
    ));
  }, []);
  const submitMessageRef = useRef<
    ((
      target: {
        viewKey: string;
        session: Session | undefined;
        profile: string | undefined;
        title: string;
        isRunning: boolean;
      },
      value: string,
      images: readonly AttachedImage[],
      files: readonly AttachedFile[],
      options?: {plan?: boolean; model?: string; tools?: string[]; executePlan?: boolean; preserveWaitBox?: boolean},
    ) => boolean) | null
  >(null);
  // Both steer POST boundaries go through here: one optimistic local steering action per actual POST,
  // its token on the request, its 202 sequence recorded, and a definitive rejection retiring the bubble
  // before the caller can fall back to a follow-up turn. The wait box keeps its own outcome handling.
  const sendSteerForView = useCallback((
    viewKey: string,
    sessionTitle: string,
    sessionRef: string,
    text: string,
    profile: string | undefined,
    signal: AbortSignal,
  ) =>
    sendOwnedSteer({
      lifecycle: transcriptLifecycleRef.current!,
      viewKey,
      text,
      timestamp: messageTime(),
      anchor: pendingAnchorFor(
        threadsRef.current[viewKey],
        assistantPresentationRef.current[viewKey]?.message != null,
      ),
      send: clientMessageId => steerSessionRun(sessionRef, text, profile, signal, clientMessageId),
      isDefinitiveRejection: error => error instanceof WaitRequestError,
      onUntracked: () => requestTranscriptRefreshRef.current?.(viewKey),
    }).then(({dispositions}) => {
      presentPendingDispositions(viewKey, sessionTitle, dispositions);
    }), [presentPendingDispositions]);
  const followUpWaitForView = useCallback((
    target: {viewKey: string; session: Session | undefined; title: string; isRunning: boolean},
    overrideMessage?: string,
  ) => {
    const viewKey = target.viewKey;
    const box = waitBoxByViewRef.current[viewKey];
    const checked = validateWaitReleaseMessage(
      overrideMessage ?? box?.draft ?? '',
      appConfig.wait_release_message_max_bytes,
    );
    if (!checked.ok) {
      setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
        failWaitReleaseInBoxState(existing, checked.error),
      ));
      return;
    }
    if (checked.message === undefined) {
      return;
    }
    const followUpMessage = checked.message;
    const requestId = createWaitReleaseRequestId();
    const submit = submitMessageRef.current;
    const started = submit?.(
      {
        viewKey,
        session: target.session,
        profile: profileOfViewKey(viewKey),
        title: target.title,
        isRunning: target.isRunning,
      },
      followUpMessage,
      [],
      [],
      {preserveWaitBox: true},
    ) === true;
    if (!started) {
      setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
        failWaitReleaseInBoxState(existing, 'Could not start a follow-up turn right now.'),
      ));
      return;
    }
    setWaitBoxByView(current => updateViewState(current, viewKey, existing => ({
      ...completeWaitSteerInBoxState(existing, requestId, followUpMessage),
      seenReplySeq: 0,
    })));
  }, []);
  const steerWaitForView = useCallback((
    target: {viewKey: string; session: Session | undefined; title: string; isRunning: boolean},
  ) => {
    const viewKey = target.viewKey;
    const session = target.session;
    const profile = profileOfViewKey(viewKey);
    if (session === undefined || !session.sessionRef) {
      return;
    }
    if (releasingWaitRefs.current.has(viewKey)) {
      return;
    }
    const box = waitBoxByViewRef.current[viewKey];
    const checked = validateWaitReleaseMessage(box?.draft ?? '', appConfig.wait_release_message_max_bytes);
    if (!checked.ok) {
      setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
        failWaitReleaseInBoxState(existing, checked.error),
      ));
      return;
    }
    if (checked.message === undefined) {
      return;
    }
    const steerMessage = checked.message;
    const requestId = createWaitReleaseRequestId();
    releasingWaitRefs.current.add(viewKey);
    setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
      existing === undefined ? undefined : {...existing, isSubmitting: true, error: null},
    ));
    const signal = AbortSignal.timeout(appConfig.wait_release_timeout_ms);
    void sendSteerForView(viewKey, target.title, session.sessionRef, steerMessage, profile, signal)
      .then(() => {
        setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
          completeWaitSteerInBoxState(existing, requestId, steerMessage),
        ));
      })
      .catch(error => {
        if (
          error instanceof WaitRequestError &&
          (error.status === 404 || error.status === 409) &&
          !activeRunTurnRefs.current.has(viewKey)
        ) {
          followUpWaitForView({...target, isRunning: false}, steerMessage);
          return;
        }
        const message = error instanceof Error ? error.message : String(error);
        setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
          failWaitReleaseInBoxState(existing, message),
        ));
      })
      .finally(() => {
        releasingWaitRefs.current.delete(viewKey);
      });
  }, [followUpWaitForView, sendSteerForView]);
  const releaseWaitForView = useCallback((
    target: {viewKey: string; session: Session | undefined; title: string; isRunning: boolean},
    waitId: string,
  ) => {
    const viewKey = target.viewKey;
    const session = target.session;
    const profile = profileOfViewKey(viewKey);
    if (session === undefined || !session.sessionRef) {
      return;
    }
    if (releasingWaitRefs.current.has(viewKey)) {
      return;
    }
    const box = waitBoxByViewRef.current[viewKey];
    const checked = validateWaitReleaseMessage(box?.draft ?? '', appConfig.wait_release_message_max_bytes);
    if (!checked.ok) {
      setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
        failWaitReleaseInBoxState(existing, checked.error),
      ));
      return;
    }
    const requestId = createWaitReleaseRequestId();
    releasingWaitRefs.current.add(viewKey);
    setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
      existing === undefined ? undefined : {...existing, isSubmitting: true, error: null},
    ));
    const signal = AbortSignal.timeout(appConfig.wait_release_timeout_ms);
    void releaseSessionRunWait(
      session.sessionRef,
      {
        wait_id: waitId,
        request_id: requestId,
        ...(checked.message === undefined ? {} : {message: checked.message}),
      },
      profile,
      signal,
    ).then(() => {
      setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
        completeWaitReleaseInBoxState(existing, waitId, requestId, checked.message),
      ));
      setWaitControlsByView(current => updateViewState(current, viewKey, existing =>
        existing === undefined
          ? undefined
          : {...existing, active: existing.active.filter(entry => entry.wait_id !== waitId)},
      ));
    }).catch(async error => {
      if (
        error instanceof WaitRequestError &&
        error.status === 409 &&
        checked.message !== undefined
      ) {
        const fallbackMessage = checked.message;
        try {
          await sendSteerForView(
            viewKey,
            target.title,
            session.sessionRef!,
            fallbackMessage,
            profile,
            AbortSignal.timeout(appConfig.wait_release_timeout_ms),
          );
          setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
            completeWaitSteerInBoxState(existing, requestId, fallbackMessage),
          ));
          return;
        } catch (steerError) {
          if (
            steerError instanceof WaitRequestError &&
            (steerError.status === 404 || steerError.status === 409) &&
            !activeRunTurnRefs.current.has(viewKey)
          ) {
            followUpWaitForView({...target, isRunning: false}, fallbackMessage);
            return;
          }
          const steerMsg = steerError instanceof Error ? steerError.message : String(steerError);
          setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
            failWaitReleaseInBoxState(existing, steerMsg),
          ));
          return;
        }
      }
      const message = error instanceof Error ? error.message : String(error);
      setWaitBoxByView(current => updateViewState(current, viewKey, existing =>
        failWaitReleaseInBoxState(existing, message),
      ));
    }).finally(() => {
      releasingWaitRefs.current.delete(viewKey);
    });
  }, [followUpWaitForView, sendSteerForView]);
  const activeSessionIdRef = useRef<string>(activeSessionId);
  const activeViewKeyRef = useRef<string>(activeViewKey);
  const activeProfileRef = useRef<string | undefined>(activeProfile);
  const activeSessionEntryRef = useRef<Session | undefined>(undefined);
  const refreshSessionsRef = useRef<(() => void) | null>(null);
  const requestTranscriptRefreshRef = useRef<((viewKey: string) => void) | null>(null);
  // Conditional polling: each resource is revalidated with the fingerprint of
  // the last body the client accepted.
  const sessionsEtagRef = useRef<string | undefined>(undefined);
  // Per view, and only while that view's caches hold the body it names: eviction
  // and resets delete the entry, so a 304 can never meet an empty view.
  const snapshotEtagsRef = useRef<Map<string, string>>(new Map());
  const transcriptLifecycleRef = useRef<TranscriptLifecycle | null>(null);
  if (transcriptLifecycleRef.current === null) {
    transcriptLifecycleRef.current = createTranscriptLifecycle({
      etags: snapshotEtagsRef.current,
      isViewRetained: viewKey => previousViewKeysRef.current?.has(viewKey) ?? false,
      onRequestRefresh: viewKey => requestTranscriptRefreshRef.current?.(viewKey),
      onPendingInputs: op => {
        setPendingInputPresentation(current => applyPendingPresentationOp(current, op));
        // The same attempt/reset/disposal ops own the view's assistant presentation; the terminal op stamps
        // the revision its clean-terminal handoff may retire.
        setAssistantPresentationByView(current => applyLifecycleOpToAssistant(current, op));
      },
    });
  }
  const activeViewRef = useRef<{
    viewKey: string;
    ref: string | undefined;
    profile: string | undefined;
  }>({
    viewKey: activeViewKey,
    ref: undefined,
    profile: activeProfile,
  });
  const loadingOlderRef = useRef(new Set<string>());
  /**
   * Messages the client fetched whole, per session.
   *
   * The snapshot keeps sending the capped copy of a large part, so a hydrated
   * message has to outlive the next poll: every server payload for a session is
   * passed through this overlay, keyed by message id, which is stable because
   * ids come from the transcript offset.
   */
  const hydratedMessagesRef = useRef<Map<string, Map<string, WebUiMessage>>>(new Map());
  const transcriptResetEpochRef = useRef(new Map<string, number>());
  const applyHydrated = useCallback(
    (uiId: string, messages: WebUiMessage[]): WebUiMessage[] => {
      const overlay = hydratedMessagesRef.current.get(uiId);
      if (overlay === undefined || overlay.size === 0) {
        return messages;
      }
      let changed = false;
      const next = messages.map(message => {
        const full = overlay.get(message.id);
        if (full === undefined || deepEqual(full, message)) {
          return message;
        }
        changed = true;
        return full;
      });
      return changed ? next : messages;
    },
    [],
  );
  const loadFullMessage = useCallback(
    (message: MessageRecord) => {
      const uiId = activeViewKeyRef.current;
      const lifecycle = transcriptLifecycleRef.current!;
      if (!previousViewKeysRef.current?.has(uiId)) {
        return;
      }
      const resetEpoch = transcriptResetEpochRef.current.get(uiId) ?? 0;
      const incarnation = lifecycle.ensureIncarnation(uiId);
      const profile = profileOfViewKey(uiId);
      const sessionRef = activeSessionEntryRef.current?.sessionRef;
      if (sessionRef === undefined) {
        return;
      }
      return fetchSessionMessage(
        sessionRef,
        message.id,
        message.cursor,
        profile,
      )
        .then(full => {
          if (
            (transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch ||
            !lifecycle.isIncarnationCurrent(uiId, incarnation)
          ) {
            return;
          }
          const overlay = hydratedMessagesRef.current.get(uiId) ?? new Map();
          overlay.set(message.id, full);
          hydratedMessagesRef.current.set(uiId, overlay);
          setThreads(current => {
            if (!lifecycle.isIncarnationCurrent(uiId, incarnation)) {
              return current;
            }
            const existing = current[uiId];
            const index = existing?.findIndex(candidate => candidate.id === message.id) ?? -1;
            if (existing === undefined || index < 0) {
              return current;
            }
            const next = [...existing];
            next[index] = full;
            return {...current, [uiId]: next};
          });
          // A message from the history block is not part of the thread.
          const block = historyBlocksRef.current[uiId];
          if (block !== undefined) {
            const index = block.messages.findIndex(candidate => candidate.id === message.id);
            if (index >= 0) {
              const messages = [...block.messages];
              messages[index] = full;
              updateHistoryBlocks(blocks =>
                lifecycle.isIncarnationCurrent(uiId, incarnation)
                  ? putHistoryBlock(blocks, uiId, {...block, messages})
                  : blocks,
              );
            }
          }
        })
        .catch(error => {
          console.warn('Unable to load the full message:', error);
        });
    },
    [updateHistoryBlocks],
  );
  // How much of the transcript is still on the server, per session.
  const [sessionPages, setSessionPages] = useState<Record<string, SessionPage>>({});
  // Runs that failed, per view. The server keeps them beside the transcript.
  const [sessionFailures, setSessionFailures] = useState<
    Record<string, readonly SessionRunFailure[]>
  >({});

  // Sessions come from the backend, so the active id can outlive its row: on the
  // first paint (before the first poll answers) and after a session is deleted
  // server-side. Reconcile instead of rendering a phantom: the configured live
  // session when the backend has it, otherwise the first session it lists. A
  // session the user picked is never taken away from them.
  useEffect(() => {
    if (sessions.length === 0 || !hasLoadedSessionsRef.current) {
      // Nothing has arrived yet: retargeting a tab against an empty list would
      // fold the views this page just restored.
      return;
    }
    const preferredLive =
      sessions.find(session => session.id === LIVE_SESSION_ID) ?? sessions[0];
    if (!sessions.some(session => session.id === activeSessionId)) {
      // The view on screen is gone: fall back to a session that exists.
      const fallback = (preferredLive ?? sessions[0]).id;
      setActiveViewKey(prev => (isPinnedViewKey(prev) ? viewKey(fallback, profileOfViewKey(prev)) : fallback));
      hasChosenSessionRef.current = false;
      return;
    }
    if (
      !isPinnedView &&
      !hasChosenSessionRef.current &&
      preferredLive !== undefined &&
      activeSessionId !== preferredLive.id
    ) {
      setActiveViewKey(preferredLive.id);
    }
  }, [activeSessionId, sessions]);

  // Undefined only before the first session list arrives, or when the backend
  // has no sessions at all: the shell renders nothing until a row exists.
  const activeSession: Session | undefined =
    sessions.find(session => session.id === activeSessionId) ?? sessions[0];

  const listGroups = useMemo(
    () => sessionListGroups(
      sessions.map(session => ({
        id: session.id,
        title: session.title,
        ...(session.rootId === undefined ? {} : {rootId: session.rootId}),
        ...(session.profiles === undefined ? {} : {profiles: session.profiles}),
        ...(session.profileNames === undefined ? {} : {profileNames: session.profileNames}),
        ...(session.activeProfile === undefined ? {} : {activeProfile: session.activeProfile}),
        ...(session.defaultProfile === undefined ? {} : {defaultProfile: session.defaultProfile}),
      })),
    ),
    [sessions],
  );
  // A session's workspace is its root. The rail groups by it, and new sessions and catalog
  // files go to the chosen one, which follows the session the user opens.
  const workspaces = useMemo(() => workspacesOf(workspaceList.workspaces, sessions), [workspaceList.workspaces, sessions]);
  const workspaceLayout = isWorkspaceLayout(workspaceList.workspaces);
  // A library request names its session's workspace only in the workspace layout. If the list
  // could not be read the layout is unknown: name it anyway, so an old layout refuses the
  // request loudly where leaving it out would read the start workspace's library silently.
  const libraryLayout = workspaceList.isReady ? workspaceLayout : workspaceList.error !== null;
  const [pickedWorkspace, setPickedWorkspace] = useState<string | undefined>(undefined);
  const openedWorkspace = sessions.find(session => session.id === activeSessionId)?.rootId;
  useEffect(() => {
    if (openedWorkspace !== undefined) setPickedWorkspace(openedWorkspace);
  }, [openedWorkspace]);
  const selectedWorkspace = effectiveWorkspace(workspaces, pickedWorkspace)?.id;
  /**
   * The rows the list shows, flattened from the same grouped model the rail
   * renders: the session's own row and one row per profile. Panes and the active
   * view are looked up here, so a profile row is a row for them too — it carries
   * its label and its run status instead of falling back to the session.
   */
  const listRows = useMemo(() => {
    const rows = new Map<string, SessionListRow>();
    for (const group of listGroups) {
      rows.set(group.ownRow.key, group.ownRow);
      for (const child of group.children) {
        if (!rows.has(child.key)) {
          rows.set(child.key, child);
        }
      }
    }
    return [...rows.values()];
  }, [listGroups]);
  const activeRow = listRows.find(row => row.key === activeViewKey);
  const [collapsedGroups, setCollapsedGroups] = useState<string[]>(() =>
    readCollapsedGroups(appConfig.session_groups_storage_key),
  );
  const changeGroupCollapsed = useCallback((sessionRef: string, isCollapsed: boolean) => {
    setCollapsedGroups(current => setGroupCollapsed(current, sessionRef, isCollapsed));
  }, []);
  useEffect(() => {
    writeCollapsedGroups(appConfig.session_groups_storage_key, collapsedGroups);
  }, [collapsedGroups]);

  /**
   * What each row's own snapshot reported about it, keyed by row.
   *
   * The session's own row is the list's record; a pinned row keeps one here, and
   * its snapshot fills it. That record is what a row *is* to the rest of the app:
   * its own transcript, model, profiles and usage, sharing the session's
   * `setting.json` with the other rows.
   */
  const [rowSessions, setRowSessions] = useState<Record<string, Session>>({});

  const forgetViewCaches = useCallback((viewKeys: ReadonlySet<string>) => {
    if (viewKeys.size === 0) {
      return;
    }
    for (const key of viewKeys) {
      transcriptResetEpochRef.current.set(
        key,
        (transcriptResetEpochRef.current.get(key) ?? 0) + 1,
      );
      hydratedMessagesRef.current.delete(key);
    }
    transcriptLifecycleRef.current?.disposeViews(viewKeys);
    updateHistoryBlocks(blocks => forgetHistoryBlocks(blocks, viewKeys));
    setThreads(current => removeViewKeys(current, viewKeys));
    setSessionPages(current => removeViewKeys(current, viewKeys));
    setSessionFailures(current => removeViewKeys(current, viewKeys));
    setRowSessions(current => removeViewKeys(current, viewKeys));
    // Keep loadingOlderRef entries until their requests settle; their captured
    // reset epoch now prevents an evicted result from repopulating the cache.
  }, [updateHistoryBlocks]);

  const activeRowSession: Session | undefined = !isPinnedView
    ? activeSession
    : rowSessions[activeViewKey] ??
      (activeSession === undefined
        ? undefined
        : {
        id: activeViewKey,
        sessionRef: activeSessionId,
        profile: activeProfile,
        // A pinned view restored before the first session list has no master row
        // yet: name it after the view rather than dereference nothing. The first
        // poll replaces this record with the session's own.
        title: viewLabel(
          activeSession?.title ?? activeViewKey,
          activeProfile === undefined ? undefined : profileLabel(activeProfile, activeSession?.profileNames),
        ),
        time: activeSession?.time ?? '',
        turns: 0,
        state: sessionUiStateForRun(rowRunStatus(activeRow, activeSession)?.status),
        activeProfile,
        ...(activeSession?.profiles === undefined
          ? {}
          : {profiles: activeSession.profiles}),
        ...(activeSession?.profileNames === undefined
          ? {}
          : {profileNames: activeSession.profileNames}),
      });

  /** Apply a live result to the row that initiated it, not its master session. */
  const updateViewSessionRecord = useCallback(
    (
      key: string,
      update: (session: Session) => Session,
      fallback?: Session,
      // A pure ownership check for a delayed write: once it fails the queued
      // update leaves the record (and a pinned row's fallback) untouched.
      isCurrent?: () => boolean,
    ) => {
      const sessionRef = sessionRefOfViewKey(key);
      if (isPinnedViewKey(key)) {
        setRowSessions(current => {
          if (isCurrent !== undefined && !isCurrent()) {
            return current;
          }
          const existing = current[key] ?? fallback;
          if (existing === undefined) {
            return current;
          }
          const next = update(existing);
          return current[key] === next ? current : {...current, [key]: next};
        });
        return;
      }
      setSessions(current => {
        if (isCurrent !== undefined && !isCurrent()) {
          return current;
        }
        let changed = false;
        const next = current.map(session => {
          if (session.id !== sessionRef) {
            return session;
          }
          const updated = update(session);
          if (updated !== session) {
            changed = true;
          }
          return updated;
        });
        return changed ? next : current;
      });
    },
    [],
  );

  /**
   * Fills a pinned row's record from its own snapshot.
   *
   * `sessionFromSnapshot` is the same builder the list uses, so a row is a
   * session in every respect — except that the name it shows is the session's
   * name plus the profile it is pinned to.
   */
  const applyRowSnapshot = useCallback(
    (
      key: string,
      sessionRef: string,
      profile: string | undefined,
      snapshot: SessionSnapshot,
      ticket?: SnapshotRequestTicket,
    ) => {
      if (profile === undefined) {
        return;
      }
      setRowSessions(current => {
        if (
          ticket !== undefined &&
          !transcriptLifecycleRef.current?.isAppliedSnapshotCurrent(ticket)
        ) {
          return current;
        }
        const fromSnapshot = sessionFromSnapshot(snapshot, key);
        const record: Session = {
          ...fromSnapshot,
          id: key,
          sessionRef,
          profile,
          title: viewLabel(fromSnapshot.title, profileLabel(profile, fromSnapshot.profileNames)),
        };
        return deepEqual(current[key], record) ? current : {...current, [key]: record};
      });
    },
    [],
  );

  const rowTurns = useMemo(() => {
    const turns: Record<string, number> = {};
    for (const [key, record] of Object.entries(rowSessions)) {
      turns[key] = record.turns;
    }
    return turns;
  }, [rowSessions]);

  const hasLiveSession = activeSession !== undefined;
  const isRunning = isSessionRunning(
    runningViewKeys.has(activeViewKey),
    rowRunStatus(activeRow, activeSession)?.status,
  );
  const activeSessionRef = activeSession?.sessionRef;

  /**
   * Fetches the turns before the oldest one this client holds. The cursor comes
   * from the server, so the transcript is extended in place instead of being
   * reloaded, and already-known messages are dropped by id.
   */
  const loadOlderMessages = useCallback(
    (session: Session | undefined, uiId: string) => {
      const page = sessionPages[uiId];
      if (
        !previousViewKeysRef.current?.has(uiId) ||
        session === undefined ||
        session.sessionRef === undefined ||
        page === undefined ||
        !page.has_more ||
        page.next_before === null ||
        loadingOlderRef.current.has(uiId)
      ) {
        return;
      }
      const lifecycle = transcriptLifecycleRef.current!;
      loadingOlderRef.current.add(uiId);
      const resetEpoch = transcriptResetEpochRef.current.get(uiId) ?? 0;
      const incarnation = lifecycle.ensureIncarnation(uiId);
      const profile = profileOfViewKey(uiId);
      void fetchSession(session.sessionRef, {
        before: page.next_before,
        generation: page.generation,
        turns: appConfig.transcript_page_turns,
        ...(profile === undefined ? {} : {profile}),
      })
        .then(result => {
          if (
            (transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch ||
            !lifecycle.isIncarnationCurrent(uiId, incarnation) ||
            result.kind !== 'ok'
          ) {
            return;
          }
          if (result.value.page?.stale_cursor) {
            // Compaction replaced the transcript after this page was issued.
            // A normal snapshot reload also refreshes the backup history block.
            requestTranscriptRefreshRef.current?.(uiId);
            refreshSessionsRef.current?.();
            return;
          }
          const older = applyHydrated(uiId, result.value.messages ?? []);
          setThreads(current => {
            if (!lifecycle.isIncarnationCurrent(uiId, incarnation)) {
              return current;
            }
            const existing = current[uiId] ?? [];
            const known = new Set(existing.map(message => message.id));
            const prepended = older.filter(message => !known.has(message.id));
            if (prepended.length === 0) {
              return current;
            }
            return {...current, [uiId]: [...prepended, ...existing]};
          });
          if (result.value.page !== undefined) {
            const pageInfo = result.value.page;
            setSessionPages(current => {
              if (!lifecycle.isIncarnationCurrent(uiId, incarnation)) {
                return current;
              }
              return {...current, [uiId]: pageInfo};
            });
          }
        })
        .catch(error => {
          console.warn('Unable to load earlier turns:', error);
        })
        .finally(() => {
          loadingOlderRef.current.delete(uiId);
        });
    },
    [applyHydrated, sessionPages],
  );

  const isCompactionInProgress = compactingSessionRef !== null;
  const frontCompactionSettings = activeRowSession?.frontCompaction ?? {
    enabled: true,
    delete_mode: 'permanent' as const,
  };
  const isFrontCompactionConfirmationOpen = frontCompactionTarget?.viewKey === activeViewKey;
  const isFrontCompactionMode =
    frontCompactionModeViewKey === activeViewKey &&
    frontCompactionSettings.enabled &&
    hasLiveSession &&
    !isRunning &&
    !isCompactionInProgress &&
    !isModelDefaultUpdating &&
    resettingViewKey === null &&
    frontCompactingViewKey === null;
  const isFrontCompactionSelectionMode =
    isFrontCompactionMode && !isFrontCompactionConfirmationOpen;
  const openFrontCompactionConfirmation = useCallback((message: MessageRecord) => {
    if (
      !isFrontCompactionSelectionMode ||
      !frontCompactionSettings.enabled ||
      !hasLiveSession ||
      isRunning ||
      isCompactionInProgress ||
      isModelDefaultUpdating ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null
    ) {
      return;
    }
    closePaneDrawersFor(activeViewKey);
    setFrontCompactionInfoViewKey(null);
    setFrontCompactionError(null);
    setFrontCompactionTarget({viewKey: activeViewKey, message});
  }, [
    activeViewKey,
    frontCompactingViewKey,
    frontCompactionSettings.enabled,
    isCompactionInProgress,
    isFrontCompactionSelectionMode,
    hasLiveSession,
    isModelDefaultUpdating,
    isRunning,
    resettingViewKey,
  ]);
  const unreadNotificationCount = unreadActivityNotificationCount(notifications);
  const hasUnreadError = hasUnreadActivityError(notifications);

  /**
   * Drops this client's view of a run without touching the run itself: the
   * server keeps it, so switching sessions or reloading can pick it up again.
   */
  const detachRun = useCallback((
    viewKey: string = activeViewKeyRef.current,
    options?: {turnId?: string; outcome?: RunTerminalOutcome; retainPartialContent?: boolean; serverEnded?: boolean},
  ) => {
    if (!noteDetachedRunTerminal(
      transcriptLifecycleRef.current ?? undefined,
      activeRunTurnRefs.current,
      viewKey,
      options,
    )) {
      return;
    }
    const controller = runAbortRefs.current.get(viewKey);
    if (controller !== undefined) {
      runAbortRefs.current.delete(viewKey);
      controller.abort();
    }
    attachedTurnRefs.current.delete(viewKey);
    attachedRunViewKeysRef.current.delete(viewKey);
    // The live content stays: only a canonical handoff, a new attempt, reset or disposal clears it.
    clearRunInteraction(viewKey);
    clearInteractionUiForView(viewKey);
    clearWaitControlsForView(viewKey);
    setRunRunningForView(viewKey, false);
  }, [
    clearInteractionUiForView,
    clearRunInteraction,
    clearWaitControlsForView,
    setRunRunningForView,
  ]);

  /**
   * Stops the run for real. Unsubscribing only closes this client's stream —
   * the server would keep running the turn — so a stop has to be asked for.
   */
  const stopRun = useCallback((target: {viewKey: string; session: Session | undefined; title: string}) => {
    const targetViewKey = target.viewKey;
    const session = target.session;
    if (session === undefined || !session.sessionRef) {
      detachRun(targetViewKey, {outcome: 'unknown', retainPartialContent: true});
      return;
    }
    if (stopPendingViewKeysRef.current.has(targetViewKey)) return;

    stopPendingViewKeysRef.current.add(targetViewKey);
    stoppedHereViewKeysRef.current.add(targetViewKey);
    const sessionRef = session.sessionRef;
    const profile = profileOfViewKey(targetViewKey);
    const targetController = runAbortRefs.current.get(targetViewKey) ?? null;
    const stopSignal = AbortSignal.timeout(appConfig.stop_request_timeout_ms);
    // Captured before the request: a "no active run" answer is evidence only for a run already
    // established now. A start still in flight may register after the server looked.
    const establishedRun = captureEstablishedRun(transcriptLifecycleRef.current ?? undefined, targetViewKey);
    // An accepted stop only cancels the server run, which may still append; only the server's
    // "no active run" answer about that established run is evidence that it ended.
    const detachStoppedView = (outcome: RunTerminalOutcome, serverEnded: boolean) => {
      if (
        targetController !== null &&
        runAbortRefs.current.get(targetViewKey) === targetController
      ) {
        detachRun(targetViewKey, {outcome, retainPartialContent: true, serverEnded});
      } else {
        refreshSessionsRef.current?.();
      }
    };
    void stopRunAfterConfirmation(
      () => stopSessionRun(sessionRef, profile, stopSignal),
      () => detachStoppedView('aborted', false),
    ).then(stopped => {
      if (!stopped) {
        stoppedHereViewKeysRef.current.delete(targetViewKey);
        detachStoppedView(
          'unknown',
          absenceConfirmsEstablishedRun(transcriptLifecycleRef.current ?? undefined, targetViewKey, establishedRun),
        );
        recordNotification({
          sessionId: session.id,
          sessionTitle: target.title,
          kind: 'info',
          title: 'No active run to stop',
          message: 'The server did not find a running request for this profile. Its status was refreshed; try Stop again if it is still working.',
        });
      }
    }).catch(error => {
      stoppedHereViewKeysRef.current.delete(targetViewKey);
      recordNotification({
        sessionId: session.id,
        sessionTitle: target.title,
        kind: 'error',
        title: 'Unable to stop run',
        message: error instanceof Error ? error.message : String(error),
      });
      console.warn('Unable to stop the run:', error);
    }).finally(() => {
      stopPendingViewKeysRef.current.delete(targetViewKey);
    });
  }, [detachRun, recordNotification]);

  /**
   * Answers the question a run is waiting on.
   *
   * A refusal — the deadline passed, or the run is no longer waiting for that
   * question — is reported as a notification, and nothing is undone locally: the
   * run's own stream publishes the question's end, so the drawer closes from the
   * server's state rather than from an assumption here.
   */
  const answerInteraction = useCallback((
    target: {viewKey: string; session: Session | undefined; title: string},
    interaction: WebUiInteraction,
    body: {decision: DraftDecision; draft?: unknown; reason?: string},
  ) => {
    const session = target.session;
    const viewKey = target.viewKey;
    const profile = profileOfViewKey(viewKey);
    if (session === undefined || !session.sessionRef) {
      return;
    }
    if (answeringInteractionRefs.current.has(viewKey)) {
      return;
    }
    answeringInteractionRefs.current.set(viewKey, interaction.id);
    answeredHereRefs.current.add(interaction.id);
    updateInteractionUiForView(viewKey, current => ({
      ...current,
      answeringInteractionId: interaction.id,
      error: undefined,
    }));
    const signal = AbortSignal.timeout(appConfig.interaction_answer_timeout_ms);
    void answerSessionRunInteraction(
      session.sessionRef,
      {interaction_id: interaction.id, ...body},
      profile,
      signal,
    ).catch(error => {
      // A refused answer did not decide anything, so the end that follows is not ours.
      answeredHereRefs.current.delete(interaction.id);
      const message = error instanceof Error ? error.message : String(error);
      updateInteractionUiForView(viewKey, current => ({...current, error: message}));
      recordNotification({
        sessionId: session.id,
        sessionTitle: target.title,
        kind: 'error',
        title: 'Unable to answer the draft',
        message,
      });
      console.warn('Unable to answer the interaction:', error);
    }).finally(() => {
      if (answeringInteractionRefs.current.get(viewKey) === interaction.id) {
        answeringInteractionRefs.current.delete(viewKey);
        updateInteractionUiForView(viewKey, current => ({
          ...current,
          answeringInteractionId: undefined,
        }));
      }
    });
  }, [
    recordNotification,
    updateInteractionUiForView,
  ]);

  /**
   * Pushes the question's deadline out by the session's own step.
   *
   * The new deadline is not computed here: the run republishes the question with
   * its own `expires_at`, so the countdown follows the server's record and every
   * open tab shows the same time left.
   */
  const extendInteraction = useCallback((
    target: {viewKey: string; session: Session | undefined; title: string},
    interaction: WebUiInteraction,
  ) => {
    const session = target.session;
    const viewKey = target.viewKey;
    const profile = profileOfViewKey(viewKey);
    if (session === undefined || !session.sessionRef) {
      return;
    }
    if (extendingInteractionRefs.current.has(viewKey)) {
      return;
    }
    extendingInteractionRefs.current.set(viewKey, interaction.id);
    updateInteractionUiForView(viewKey, current => ({
      ...current,
      extendingInteractionId: interaction.id,
      error: undefined,
    }));
    const signal = AbortSignal.timeout(appConfig.interaction_answer_timeout_ms);
    void extendSessionRunInteraction(
      session.sessionRef,
      {interaction_id: interaction.id},
      profile,
      signal,
    ).catch(error => {
      const message = error instanceof Error ? error.message : String(error);
      updateInteractionUiForView(viewKey, current => ({...current, error: message}));
      recordNotification({
        sessionId: session.id,
        sessionTitle: target.title,
        kind: 'error',
        title: 'Unable to extend the draft',
        message,
      });
      console.warn('Unable to extend the interaction:', error);
    }).finally(() => {
      if (extendingInteractionRefs.current.get(viewKey) === interaction.id) {
        extendingInteractionRefs.current.delete(viewKey);
        updateInteractionUiForView(viewKey, current => ({
          ...current,
          extendingInteractionId: undefined,
        }));
      }
    });
  }, [
    recordNotification,
    updateInteractionUiForView,
  ]);

  /** Compacts one pane's conversation, whichever pane holds focus. */
  const compactSessionFor = useCallback(async (target: PaneActionTarget) => {
    const sessionRef = target.sessionRef;
    if (
      !target.isLive ||
      !sessionRef ||
      target.isRunning ||
      isCompactionInProgress ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null
    ) {
      return;
    }

    setCompactingSessionRef(sessionRef);
    const lifecycle = transcriptLifecycleRef.current!;
    try {
      // Compaction rewrites one profile's transcript, so it must be the profile
      // this view is showing — not the session's stored default. Only an
      // operation that still owns the view after the await may reset its
      // lifecycle and caches: a disposed, reopened or newly attached view keeps
      // its own state.
      const operation = await runOwnedViewOperation({
        lifecycle,
        viewKey: target.viewKey,
        invalidateOnEntry: false,
        perform: () => compactSession(sessionRef, target.profile),
        invalidateOn: outcome => outcome.ok && outcome.value.compacted,
      });
      if (!operation.ok) {
        throw operation.error;
      }
      const result = operation.value;
      // Ownership is re-checked here, on resumption: another continuation may
      // have replaced the view after the helper settled.
      const owner = currentViewOperationOwner(lifecycle, operation);
      if (owner !== undefined && result.compacted) {
        transcriptResetEpochRef.current.set(
          target.viewKey,
          (transcriptResetEpochRef.current.get(target.viewKey) ?? 0) + 1,
        );
        hydratedMessagesRef.current.delete(target.viewKey);
        requestTranscriptRefreshRef.current?.(target.viewKey);
        refreshSessionsRef.current?.();
      }
      if (owner !== undefined && result.usage !== undefined) {
        updateViewSessionRecord(
          target.viewKey,
          session => ({...session, usage: result.usage}),
          target.session,
          () => lifecycle.isViewOperationCurrent(owner),
        );
      }
      const message = result.compacted
        ? `History compacted: retained ${result.retained_items} of ${result.compacted_items} items.`
        : `No compaction needed; ${result.retained_items} items retained.`;
      recordNotification({
        sessionId: sessionRefOfViewKey(target.viewKey),
        sessionTitle: target.title,
        kind: 'info',
        title: result.compacted ? 'History compacted' : 'No compaction needed',
        message,
      });
    } catch (error) {
      recordNotification({
        sessionId: sessionRefOfViewKey(target.viewKey),
        sessionTitle: target.title,
        kind: 'error',
        title: 'Compaction failed',
        message: error instanceof Error ? error.message : String(error),
      });
    } finally {
      setCompactingSessionRef(current => current === sessionRef ? null : current);
    }
  }, [
    isCompactionInProgress,
    recordNotification,
    resettingViewKey,
    frontCompactingViewKey,
    updateViewSessionRecord,
  ]);

  /** Writes a state-context block for one pane's profile. */
  const requestStateContext = useCallback(
    async (prompt: string, preview: boolean, target: PaneActionTarget) => {
      const sessionRef = target.sessionRef;
      if (!sessionRef) {
        throw new Error('no live session is selected');
      }
      const result = await writeSessionStateContext(
        sessionRef,
        {prompt, preview},
        target.profile,
      );
      if (!preview && result.written) {
        recordNotification({
          sessionId: sessionRefOfViewKey(target.viewKey),
          sessionTitle: target.title,
          kind: 'info',
          title: 'State context written',
          message: `A ${result.bytes ?? 0}-byte block will be sent with the next request.`,
        });
      }
      return result;
    },
    [recordNotification],
  );

  /**
   * Clears one pane's conversation.
   *
   * The pane is the target, not the focused view: each pane shows its own reset
   * confirmation, and the one the user confirmed is the one that must be reset.
   */
  const resetSessionFor = useCallback(async (target: PaneActionTarget) => {
    const sessionRef = target.sessionRef;
    const targetViewKey = target.viewKey;
    const targetProfile = target.profile;
    const targetRowSession = target.session;
    if (
      !target.isLive ||
      !sessionRef ||
      target.isRunning ||
      isCompactionInProgress ||
      isModelDefaultUpdating ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null
    ) {
      return;
    }

    setResettingViewKey(targetViewKey);
    setResetErrorByView(current => updateViewState(current, targetViewKey, () => undefined));
    const lifecycle = transcriptLifecycleRef.current!;
    try {
      // The entry reset drops every snapshot started before the request; the
      // owner captured after it decides whether the completion, success or
      // failure, may still touch this view.
      const operation = await runOwnedViewOperation({
        lifecycle,
        viewKey: targetViewKey,
        invalidateOnEntry: true,
        perform: () => resetSession(sessionRef, targetProfile),
        invalidateOn: () => true,
      });
      // Ownership is re-checked here, on resumption: another continuation may
      // have replaced the view after the helper settled.
      const owner = currentViewOperationOwner(lifecycle, operation);
      if (owner === undefined) {
        // A disposed, reopened or newly attached view owns its own state now.
        if (operation.ok) {
          recordNotification({
            sessionId: targetViewKey,
            sessionTitle: targetRowSession.title,
            kind: 'info',
            title: 'Chat reset',
            message: 'The selected profile row was cleared.',
          });
        } else {
          recordNotification({
            sessionId: targetViewKey,
            sessionTitle: targetRowSession.title,
            kind: 'error',
            title: 'Chat reset failed',
            message: operation.error instanceof Error ? operation.error.message : String(operation.error),
          });
        }
        return;
      }
      const isOwned = () => lifecycle.isViewOperationCurrent(owner);
      transcriptResetEpochRef.current.set(
        targetViewKey,
        (transcriptResetEpochRef.current.get(targetViewKey) ?? 0) + 1,
      );
      sessionsEtagRef.current = undefined;
      snapshotEtagsRef.current.delete(targetViewKey);
      if (!operation.ok) {
        const message = operation.error instanceof Error ? operation.error.message : String(operation.error);
        setResetErrorByView(current =>
          isOwned() ? updateViewState(current, targetViewKey, () => message) : current,
        );
        recordNotification({
          sessionId: targetViewKey,
          sessionTitle: targetRowSession.title,
          kind: 'error',
          title: 'Chat reset failed',
          message,
        });
        requestTranscriptRefreshRef.current?.(targetViewKey);
        refreshSessionsRef.current?.();
        return;
      }
      hydratedMessagesRef.current.delete(targetViewKey);
      loadingOlderRef.current.delete(targetViewKey);
      setThreads(current => isOwned() ? {...current, [targetViewKey]: []} : current);
      setSessionFailures(current =>
        isOwned() ? removeViewKeys(current, new Set([targetViewKey])) : current,
      );
      setSessionPages(current => {
        if (!isOwned() || !(targetViewKey in current)) {
          return current;
        }
        const next = {...current};
        delete next[targetViewKey];
        return next;
      });
      updateHistoryBlocks(blocks => isOwned() ? forgetHistoryBlock(blocks, targetViewKey) : blocks);
      updateViewSessionRecord(
        targetViewKey,
        session => ({
          ...session,
          turns: 0,
          usage: {
            completed_responses: 0,
            responses_with_usage: 0,
            turn_count: 0,
            history_partial: false,
          },
        }),
        targetRowSession,
        isOwned,
      );
      setResetDrawers(current => closePaneDrawer(current, targetViewKey));
      setFrontCompactionInfoViewKey(current => current === targetViewKey ? null : current);
      setFrontCompactionTarget(current => current?.viewKey === targetViewKey ? null : current);
      setFrontCompactionModeViewKey(current => current === targetViewKey ? null : current);
      setFrontCompactionError(null);
      recordNotification({
        sessionId: targetViewKey,
        sessionTitle: targetRowSession.title,
        kind: 'info',
        title: 'Chat reset',
        message: 'The selected profile row was cleared.',
      });
      requestTranscriptRefreshRef.current?.(targetViewKey);
      refreshSessionsRef.current?.();
    } finally {
      setResettingViewKey(current => current === targetViewKey ? null : current);
    }
  }, [
    isCompactionInProgress,
    isModelDefaultUpdating,
    recordNotification,
    resettingViewKey,
    frontCompactingViewKey,
    updateHistoryBlocks,
    updateViewSessionRecord,
  ]);

  /** Removes one pane's provider run from the selected message onward. */
  const frontCompactActiveSession = useCallback(async (message: MessageRecord, target: PaneActionTarget) => {
    const sessionRef = target.sessionRef;
    const targetViewKey = target.viewKey;
    const targetProfile = target.profile;
    const targetRowSession = target.session;
    if (
      !target.isLive ||
      !sessionRef ||
      target.session.frontCompaction?.enabled === false ||
      !isActiveTranscriptUserMessage(message) ||
      target.isRunning ||
      isCompactionInProgress ||
      isModelDefaultUpdating ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null
    ) {
      return;
    }

    setFrontCompactingViewKey(targetViewKey);
    setFrontCompactionError(null);
    transcriptResetEpochRef.current.set(
      targetViewKey,
      (transcriptResetEpochRef.current.get(targetViewKey) ?? 0) + 1,
    );
    const lifecycle = transcriptLifecycleRef.current!;
    try {
      const operation = await runOwnedViewOperation({
        lifecycle,
        viewKey: targetViewKey,
        invalidateOnEntry: true,
        perform: () => frontCompactSessionFromMessage(sessionRef, message.id, targetProfile),
        invalidateOn: () => true,
      });
      // Ownership is re-checked here, on resumption: another continuation may
      // have replaced the view after the helper settled.
      const owner = currentViewOperationOwner(lifecycle, operation);
      if (owner === undefined) {
        // A disposed, reopened or newly attached view owns its own state now.
        if (operation.ok) {
          recordNotification({
            sessionId: targetViewKey,
            sessionTitle: targetRowSession.title,
            kind: 'info',
            title: 'History trimmed',
            message: operation.value.delete_mode === 'recoverable'
              ? `Removed messages were archived as ${operation.value.archive_name}.`
              : 'The selected provider run and all later active messages were removed.',
          });
        } else {
          recordNotification({
            sessionId: targetViewKey,
            sessionTitle: targetRowSession.title,
            kind: 'error',
            title: 'History trim failed',
            message: operation.error instanceof Error ? operation.error.message : String(operation.error),
          });
        }
        return;
      }
      const isOwned = () => lifecycle.isViewOperationCurrent(owner);
      sessionsEtagRef.current = undefined;
      snapshotEtagsRef.current.delete(targetViewKey);
      if (!operation.ok) {
        const messageText = operation.error instanceof Error ? operation.error.message : String(operation.error);
        setFrontCompactionError(messageText);
        recordNotification({
          sessionId: targetViewKey,
          sessionTitle: targetRowSession.title,
          kind: 'error',
          title: 'History trim failed',
          message: messageText,
        });
        requestTranscriptRefreshRef.current?.(targetViewKey);
        refreshSessionsRef.current?.();
        return;
      }
      const result = operation.value;
      hydratedMessagesRef.current.delete(targetViewKey);
      loadingOlderRef.current.delete(targetViewKey);
      setThreads(current => isOwned() ? {...current, [targetViewKey]: []} : current);
      setSessionFailures(current =>
        isOwned() ? removeViewKeys(current, new Set([targetViewKey])) : current,
      );
      setSessionPages(current => {
        if (!isOwned() || !(targetViewKey in current)) {
          return current;
        }
        const next = {...current};
        delete next[targetViewKey];
        return next;
      });
      updateHistoryBlocks(blocks => isOwned() ? forgetHistoryBlock(blocks, targetViewKey) : blocks);
      setFrontCompactionInfoViewKey(null);
      setFrontCompactionTarget(null);
      setFrontCompactionModeViewKey(null);
      recordNotification({
        sessionId: targetViewKey,
        sessionTitle: targetRowSession.title,
        kind: 'info',
        title: 'History trimmed',
        message: result.delete_mode === 'recoverable'
          ? `Removed messages were archived as ${result.archive_name}.`
          : 'The selected provider run and all later active messages were removed.',
      });
      requestTranscriptRefreshRef.current?.(targetViewKey);
      refreshSessionsRef.current?.();
    } finally {
      setFrontCompactingViewKey(current => current === targetViewKey ? null : current);
    }
  }, [
    frontCompactingViewKey,
    isCompactionInProgress,
    isModelDefaultUpdating,
    recordNotification,
    resettingViewKey,
    updateHistoryBlocks,
  ]);

  /**
   * Sends from one pane.
   *
   * `target` is the pane's own view, session and run state, so a background pane
   * writes into its transcript and its run slot and nowhere else.
   */
  const submitMessage = useCallback(
    (
      target: {
        viewKey: string;
        session: Session | undefined;
        profile: string | undefined;
        title: string;
        isRunning: boolean;
      },
      value: string,
      images: readonly AttachedImage[],
      files: readonly AttachedFile[],
      options: {plan?: boolean; model?: string; tools?: string[]; executePlan?: boolean; preserveWaitBox?: boolean} = {},
    ) => {
      const trimmedValue = value.trim();
      const executePlan = options.executePlan === true;
      if (
        // Carrying out a plan needs no text: the server sends its execute prompt.
        (!trimmedValue && images.length === 0 && files.length === 0 && !executePlan) ||
        target.isRunning ||
        resettingViewKey === target.viewKey ||
        frontCompactingViewKey === target.viewKey ||
        // A row the server has not described yet has no transcript to run in:
        // the composer keeps its draft instead of writing a message nowhere.
        target.session?.sessionRef === undefined
      ) {
        return false;
      }
      // The session's configured model cannot be used and the server runs no other in its place:
      // the user picks a model first, so the draft is kept and no input is stored.
      const modelBlock = runModelBlock(target.session, options.model);
      if (modelBlock !== undefined) {
        recordNotification({
          sessionId: sessionRefOfViewKey(target.viewKey),
          sessionTitle: target.title,
          kind: 'error',
          title: 'Choose a model',
          message: modelBlock,
        });
        return false;
      }

      // The view's own transcript and run slot: a pinned tab must not write into
      // the session's default profile.
      const sessionId = target.viewKey;
      const sessionRef = target.session?.sessionRef;
      const lifecycle = transcriptLifecycleRef.current!;
      const attempt = lifecycle.beginRunAttempt(sessionId, {kind: 'submit'});
      const attemptId = attempt.attemptId;
      // One local action for this submit: its id is the bubble's, its optional token goes on the request.
      const inputAction = createPendingInputAction();
      const userMessage: MessageRecord = {
        id: inputAction.localId,
        sender: 'user',
        // The server stores the execute prompt itself; the echo names the action.
        text: executePlan
          ? [appConfig.plan_mode_execute_message, trimmedValue].filter(part => part !== '').join('\n\n')
          : trimmedValue,
        timestamp: messageTime(),
        ...(images.length === 0 ? {} : {sentImages: images.map(image => image.dataUrl)}),
        ...(files.length === 0 ? {} : {sentFiles: files.map(file => file.name)}),
      };

      // The bubble is a pending overlay, not a canonical row: a snapshot replaces only canonical rows,
      // and the overlay goes once the snapshot causally shows (or a definitive rejection drops) it.
      lifecycle.enqueuePendingInput(sessionId, attemptId, {
        origin: 'initiating',
        localId: inputAction.localId,
        message: userMessage,
        ...(inputAction.clientMessageId === undefined
          ? {}
          : {clientMessageId: inputAction.clientMessageId}),
        anchor: pendingAnchorFor(
          threadsRef.current[sessionId],
          assistantPresentationRef.current[sessionId]?.message != null,
        ),
      });
      updateViewSessionRecord(
        sessionId,
        session => ({...session, turns: session.turns + 1, state: 'accent'}),
        target.session,
      );
      attachedRunViewKeysRef.current.delete(sessionId);
      setRunRunningForView(sessionId, true);
      clearRunInteraction(sessionId);
      clearInteractionUiForView(sessionId);
      if (options.preserveWaitBox !== true) {
        clearWaitControlsForView(sessionId, {resetBox: true});
      }

      const controller = new AbortController();
      const isOwnedStreamCallback = () =>
        !controller.signal.aborted &&
        runAbortRefs.current.get(sessionId) === controller &&
        lifecycle.isAttemptCurrent(sessionId, attemptId);
      let finalReplyText: string | undefined;
      runAbortRefs.current.set(sessionId, controller);
      void streamSessionRun(sessionRef, executePlan ? trimmedValue : buildRunInput(trimmedValue, images, files), {
        signal: controller.signal,
        ...(options.plan === true ? {plan: true} : {}),
        ...(options.model === undefined ? {} : {model: options.model}),
        ...(options.tools === undefined ? {} : {tools: options.tools}),
        ...(executePlan ? {executePlan: true} : {}),
        ...(target.profile === undefined ? {} : {profile: target.profile}),
        ...(inputAction.clientMessageId === undefined
          ? {}
          : {clientMessageId: inputAction.clientMessageId}),
        onRun: run => {
          if (!isOwnedStreamCallback()) {
            return;
          }
          if (!lifecycle.bindRunTurnId(sessionId, attemptId, run.turn_id).bound) {
            return;
          }
          presentAssistant({kind: 'bind', viewKey: sessionId, attemptId, turnId: run.turn_id});
          recordRunStarted(sessionId, run.turn_id);
        },
        onInputAccepted: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              target.title,
              lifecycle.noteInputAccepted(sessionId, attemptId, event),
            );
          }
        },
        onSteer: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              target.title,
              lifecycle.noteSteer(sessionId, attemptId, event),
            );
          }
        },
        onSteerState: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              target.title,
              lifecycle.noteSteerState(sessionId, attemptId, event),
            );
          }
        },
        onSteerDropped: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              target.title,
              lifecycle.noteSteerDropped(sessionId, attemptId, event),
            );
          }
        },
        onInteraction: (turnId, interaction) => {
          if (isOwnedStreamCallback()) {
            recordRunInteraction(sessionId, turnId, interaction);
          }
        },
        onInteractionEnd: (turnId, end) => {
          if (isOwnedStreamCallback()) {
            recordInteractionEnd(sessionId, target.title, turnId, end);
          }
        },
        onHookReport: (turnId, report) => {
          if (isOwnedStreamCallback()) {
            recordHookReport(sessionId, target.title, turnId, report);
          }
        },
        onProviderRetry: (turnId, wait) => {
          if (isOwnedStreamCallback()) {
            recordRunRetry(sessionId, turnId, wait);
          }
        },
        onWaitControls: (turnId, state) => {
          if (isOwnedStreamCallback()) {
            recordWaitControls(sessionId, turnId, state);
          }
        },
        onReconnecting: state => {
          if (isOwnedStreamCallback()) {
            recordRunReconnect(sessionId, controller, state);
          }
        },
        onMessage: message => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'message', viewKey: sessionId, attemptId, message});
          }
        },
        onDelta: (messageId, index, append) => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'delta', viewKey: sessionId, attemptId, messageId, index, append});
          }
        },
        onPart: (messageId, index, part) => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'part', viewKey: sessionId, attemptId, messageId, index, part});
          }
        },
        onCompleted: message => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'message', viewKey: sessionId, attemptId, message});
          }
        },
        onUsage: usage => {
          if (isOwnedStreamCallback()) {
            updateViewSessionRecord(
              sessionId,
              session => ({...session, usage}),
              target.session,
            );
          }
        },
      })
        .then(result => {
          if (!isOwnedStreamCallback()) {
            return;
          }
          // A finished stream (done/completed) is the server's own ending. Idle is only absence: it is
          // evidence when this stream had observed the run it now finds gone, never after an ambiguous
          // start failure whose run frame was not seen (the start may still register).
          const serverEnded = settledSubmitServerEnded(
            result,
            lifecycle.getViewState(sessionId)?.activeAttempt?.turnId,
          );
          if (isRunOutcomeUnknown(result)) {
            lifecycle.noteRunTerminal(sessionId, attemptId, {
              outcome: 'unknown',
              retainPartialContent: true,
              serverEnded,
            });
            // The run's retained state expired during a reconnect. A failed run
            // leaves no transcript record, so say the outcome is unknown instead
            // of staying silent. The refresh in `finally` loads the transcript.
            recordNotification(
              runOutcomeUnknownNotification(sessionId, target.title),
            );
            updateViewSessionRecord(
              sessionId,
              session => ({...session, state: 'warning'}),
              target.session,
            );
            return;
          }
          finalReplyText = result.message?.text;
          // The reply stays the view's owned live presentation until a canonical snapshot takes over;
          // it is never written into the canonical rows. It is presented before the terminal is noted, so
          // the terminal's witnessed revision (its clean handoff permission) includes this final content.
          if (result.message !== undefined) {
            presentAssistant({kind: 'message', viewKey: sessionId, attemptId, message: result.message});
          } else {
            const noticeText = 'The run completed without text output.';
            presentAssistant({
              kind: 'notice',
              viewKey: sessionId,
              attemptId,
              message: {
                id: `${sessionId}-assistant-${Date.now()}`,
                sender: 'assistant',
                text: noticeText,
                timestamp: messageTime(),
                parts: [{type: 'text', text: noticeText}],
                status: 'complete',
              },
            });
          }
          lifecycle.noteRunTerminal(sessionId, attemptId, {
            outcome: 'completed',
            retainPartialContent:
              result.message === undefined || result.message.status === 'streaming',
            serverEnded,
          });
          updateViewSessionRecord(
            sessionId,
            session => ({...session, state: 'success'}),
            target.session,
          );
        })
        .catch(error => {
          if (!isOwnedStreamCallback()) {
            return;
          }
          const message = error instanceof Error ? error.message : String(error);
          // Only the server's refusal of the start request proves the input was not stored; any other
          // failure may follow a stored input and leaves the bubble to the snapshots.
          if (error instanceof RunStartRejectedError) {
            lifecycle.failPendingInputRequest(sessionId, attemptId, inputAction.localId, message);
          }
          lifecycle.noteRunTerminal(sessionId, attemptId, runStreamFailureTerminal(error));
          recordNotification({
            sessionId,
            sessionTitle: target.title,
            kind: 'error',
            title: 'Run failed',
            message,
          });
          updateViewSessionRecord(
            sessionId,
            session => ({...session, state: 'warning'}),
            target.session,
          );
        })
        .finally(() => {
          const cleanup = settleRunCleanup(lifecycle, {
            viewKey: sessionId,
            attemptId,
            controllerOwned: runAbortRefs.current.get(sessionId) === controller,
            aborted: controller.signal.aborted,
          });
          if (!cleanup.releaseController) {
            return;
          }
          runAbortRefs.current.delete(sessionId);
          attachedRunViewKeysRef.current.delete(sessionId);
          clearRunInteraction(sessionId);
          clearInteractionUiForView(sessionId);
          clearWaitControlsForView(sessionId, {finalReplyText});
          // The live content stays for the canonical handoff; only the run's resources are released.
          setRunRunningForView(sessionId, false);
          // While this controller held the view's run slot no other run could
          // write the slot's live, interaction or running state, so releasing it
          // is safe even for an invalidated (disposed) attempt. Only the
          // lifecycle-owned attempt finalizes the view: its terminal barrier
          // already requested the transcript refresh, and the committed
          // transcript is authoritative now: refresh instead of
          // waiting for the next poll, which this run had slowed to the
          // streaming cadence.
          if (cleanup.finalizeView) {
            refreshSessionsRef.current?.();
          }
        });
      return true;

      return true;
    },
    [
      recordNotification,
      presentPendingDispositions,
      resettingViewKey,
      frontCompactingViewKey,
      presentAssistant,
      recordRunStarted,
      recordInteractionEnd,
      recordHookReport,
      recordRunInteraction,
      recordRunRetry,
      recordRunReconnect,
      clearRunInteraction,
      clearInteractionUiForView,
      clearWaitControlsForView,
      recordWaitControls,
      setRunRunningForView,
      updateViewSessionRecord,
    ],
  );

  /**
   * Re-attaches to a run that is already in flight on the server — the case
   * after a reload, where only the server still knows about it. The stream
   * replays the current snapshot of the message, then continues live.
   */
  const attachToRun = useCallback(
    (
      sessionId: string,
      sessionRef: string,
      turnId: string,
      sessionTitle: string,
      profile: string | undefined,
      fallbackSession: Session,
    ) => {
      if (!canAttachRunToView(attachedTurnRefs.current, runAbortRefs.current, sessionId, turnId)) {
        return;
      }
      const lifecycle = transcriptLifecycleRef.current!;
      const attempt = lifecycle.beginRunAttempt(sessionId, {kind: 'attach', turnId});
      const attemptId = attempt.attemptId;
      attachedTurnRefs.current.set(sessionId, turnId);
      attachedRunViewKeysRef.current.add(sessionId);
      // The pane was hydrated before this run began, so it lacks the run's user
      // message, which the stream never carries: the attempt cleared its etag, so
      // the snapshot requested below is unconditional.
      const controller = new AbortController();
      const isOwnedStreamCallback = () =>
        !controller.signal.aborted &&
        runAbortRefs.current.get(sessionId) === controller &&
        lifecycle.isAttemptCurrent(sessionId, attemptId);
      runAbortRefs.current.set(sessionId, controller);
      setRunRunningForView(sessionId, true);
      clearRunInteraction(sessionId);
      clearInteractionUiForView(sessionId);
      clearWaitControlsForView(sessionId);
      recordRunStarted(sessionId, turnId);
      requestTranscriptRefreshRef.current?.(sessionId);
      refreshSessionsRef.current?.();
      let finalReplyText: string | undefined;

      void attachSessionRun(sessionRef, {
        signal: controller.signal,
        ...(profile === undefined ? {} : {profile}),
        onRun: run => {
          if (!isOwnedStreamCallback()) {
            return;
          }
          if (!lifecycle.bindRunTurnId(sessionId, attemptId, run.turn_id).bound) {
            return;
          }
          presentAssistant({kind: 'bind', viewKey: sessionId, attemptId, turnId: run.turn_id});
          recordRunStarted(sessionId, run.turn_id);
        },
        onInputAccepted: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              sessionTitle,
              lifecycle.noteInputAccepted(sessionId, attemptId, event),
            );
          }
        },
        onSteer: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              sessionTitle,
              lifecycle.noteSteer(sessionId, attemptId, event),
            );
          }
        },
        onSteerState: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              sessionTitle,
              lifecycle.noteSteerState(sessionId, attemptId, event),
            );
          }
        },
        onSteerDropped: event => {
          if (isOwnedStreamCallback()) {
            presentPendingDispositions(
              sessionId,
              sessionTitle,
              lifecycle.noteSteerDropped(sessionId, attemptId, event),
            );
          }
        },
        onInteraction: (pendingTurnId, interaction) => {
          if (isOwnedStreamCallback()) {
            recordRunInteraction(sessionId, pendingTurnId, interaction);
          }
        },
        onInteractionEnd: (endTurnId, end) => {
          if (isOwnedStreamCallback()) {
            recordInteractionEnd(sessionId, sessionTitle, endTurnId, end);
          }
        },
        onHookReport: (reportTurnId, report) => {
          if (isOwnedStreamCallback()) {
            recordHookReport(sessionId, sessionTitle, reportTurnId, report);
          }
        },
        onProviderRetry: (pendingTurnId, wait) => {
          if (isOwnedStreamCallback()) {
            recordRunRetry(sessionId, pendingTurnId, wait);
          }
        },
        onWaitControls: (pendingTurnId, state) => {
          if (isOwnedStreamCallback()) {
            recordWaitControls(sessionId, pendingTurnId, state);
          }
        },
        onReconnecting: state => {
          if (isOwnedStreamCallback()) {
            recordRunReconnect(sessionId, controller, state);
          }
        },
        onMessage: message => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'message', viewKey: sessionId, attemptId, message});
          }
        },
        onDelta: (messageId, index, append) => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'delta', viewKey: sessionId, attemptId, messageId, index, append});
          }
        },
        onPart: (messageId, index, part) => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'part', viewKey: sessionId, attemptId, messageId, index, part});
          }
        },
        onCompleted: message => {
          if (isOwnedStreamCallback()) {
            presentAssistant({kind: 'message', viewKey: sessionId, attemptId, message});
          }
        },
        onUsage: usage => {
          if (isOwnedStreamCallback()) {
            updateViewSessionRecord(
              sessionId,
              session => ({...session, usage}),
              fallbackSession,
            );
          }
        },
      })
        .then(result => {
          if (!isOwnedStreamCallback()) {
            return;
          }
          // A settled stream is the server's own ending (done/completed, or idle: the run's
          // retained state expired or nothing runs), so each terminal below carries server-end evidence.
          if (isRunOutcomeUnknown(result)) {
            lifecycle.noteRunTerminal(sessionId, attemptId, {
              outcome: 'unknown',
              retainPartialContent: true,
              serverEnded: true,
            });
            // Attached, then the connection dropped and the server released the
            // run before the reconnect. Only that case sets `idle`; an attach that
            // finds nothing running stays silent.
            recordNotification(runOutcomeUnknownNotification(sessionId, sessionTitle));
            updateViewSessionRecord(
              sessionId,
              session => ({...session, state: 'warning'}),
              fallbackSession,
            );
            return;
          }
          if (result.message === undefined) {
            lifecycle.noteRunTerminal(sessionId, attemptId, {
              outcome: 'unknown',
              retainPartialContent: true,
              serverEnded: true,
            });
            return;
          }
          finalReplyText = result.message.text;
          // Kept as the owned live presentation until a canonical snapshot takes over; presented before the
          // terminal is noted, so the terminal's witnessed revision includes this final content.
          presentAssistant({kind: 'message', viewKey: sessionId, attemptId, message: result.message});
          lifecycle.noteRunTerminal(sessionId, attemptId, {
            outcome: 'completed',
            retainPartialContent: result.message.status === 'streaming',
            serverEnded: true,
          });
          updateViewSessionRecord(
            sessionId,
            session => ({...session, state: 'success'}),
            fallbackSession,
          );
        })
        .catch(error => {
          if (!isOwnedStreamCallback()) {
            return;
          }
          const message = error instanceof Error ? error.message : String(error);
          lifecycle.noteRunTerminal(sessionId, attemptId, runStreamFailureTerminal(error));
          recordNotification({
            sessionId,
            sessionTitle,
            kind: 'error',
            title: 'Live run connection failed',
            message,
          });
          updateViewSessionRecord(
            sessionId,
            session => ({...session, state: 'warning'}),
            fallbackSession,
          );
          console.warn('Unable to attach to the running session:', error);
        })
        .finally(() => {
          const cleanup = settleRunCleanup(lifecycle, {
            viewKey: sessionId,
            attemptId,
            controllerOwned: runAbortRefs.current.get(sessionId) === controller,
            aborted: controller.signal.aborted,
          });
          if (!cleanup.releaseController) {
            return;
          }
          // Keep the discovered turn until the next snapshot reports that it
          // finished, preventing an attach loop while another client streams it.
          runAbortRefs.current.delete(sessionId);
          attachedRunViewKeysRef.current.delete(sessionId);
          clearRunInteraction(sessionId);
          clearInteractionUiForView(sessionId);
          clearWaitControlsForView(sessionId, {finalReplyText});
          // The live content stays for the canonical handoff; only the run's resources are released.
          setRunRunningForView(sessionId, false);
          // While this controller held the view's run slot no other run could
          // write the slot's live, interaction or running state, so releasing it
          // is safe even for an invalidated (disposed) attempt. Only the
          // lifecycle-owned attempt finalizes the view: its terminal barrier
          // already requested the transcript refresh, and the committed
          // transcript is authoritative now: let the poll replace
          // the locally appended copy instead of waiting for the next tick.
          if (cleanup.finalizeView) {
            refreshSessionsRef.current?.();
          }
        });
    },
    [
      presentAssistant,
      clearInteractionUiForView,
      clearRunInteraction,
      clearWaitControlsForView,
      presentPendingDispositions,
      recordWaitControls,
      recordNotification,
      recordInteractionEnd,
      recordHookReport,
      recordRunInteraction,
      recordRunRetry,
      recordRunReconnect,
      recordRunStarted,
      setRunRunningForView,
      updateViewSessionRecord,
    ],
  );

  /** Move the visible composer and transcript without disturbing another view's run. */
  const activateView = useCallback((nextViewKey: string) => {
    hasChosenSessionRef.current = true;
    setIsReadmeShown(false);
    if (nextViewKey === activeViewKeyRef.current) {
      return;
    }
    setActiveViewKey(nextViewKey);
  }, []);

  /**
   * Forks a pane's conversation before one of its user messages into a new session, opens it,
   * and leaves that message's text in the new session's draft so it can be asked again. The
   * handler of each view is kept, so the transcript rows (memoised on it) do not re-render.
   */
  // The view a fork opens once the session list holds it: activating it earlier would be
  // undone, since a view the list does not know is pruned back to the one before.
  const [pendingForkView, setPendingForkView] = useState<string | null>(null);
  useEffect(() => {
    if (pendingForkView === null || !listRows.some(row => row.key === pendingForkView)) return;
    setPendingForkView(null);
    activateView(pendingForkView);
  }, [activateView, listRows, pendingForkView]);
  const forkTargetsRef = useRef(new Map<string, {sessionRef: string; profile: string | undefined; effectiveProfile: string | undefined; title: string; profileNames?: Record<string, string>}>());
  const forkHandlersRef = useRef(new Map<string, (message: MessageRecord, keepTurn: boolean) => void>());
  // The fork or duplicate the dialog asks a name for: what to copy and where it came from.
  type PendingFork = {
    request: ForkDialogRequest;
    sessionRef: string;
    profile: string | undefined;
    sourceTitle: string;
    paneKey: string;
    message?: MessageRecord;
    keepTurn?: boolean;
  };
  const [pendingFork, setPendingFork] = useState<PendingFork | null>(null);
  const [forkBusy, setForkBusy] = useState(false);
  // keepTurn false forks before a user message and puts its text in the new draft; true
  // forks after the message's turn, with an empty draft. The fork goes into a new profile of
  // the same session, named in the dialog.
  const forkFromMessage = useCallback((paneKey: string, message: MessageRecord, keepTurn: boolean) => {
    const target = forkTargetsRef.current.get(paneKey);
    if (target === undefined) return;
    if (target.effectiveProfile === undefined) {
      recordNotification({
        sessionId: paneKey,
        sessionTitle: target.title,
        kind: 'error',
        title: 'Could not fork the conversation',
        message: 'The session has not said which profile this pane shows yet; open the profile from the list and fork again.',
      });
      return;
    }
    const slash = target.effectiveProfile.indexOf('/');
    setPendingFork({
      request: {
        mode: 'fork',
        kind: 'profile',
        sourceLabel: profileLabel(target.effectiveProfile, target.profileNames),
        defaultName: forkProfileName(target.effectiveProfile, appConfig.fork_session_suffix, Date.now()),
        ...(slash < 0 ? {} : {category: target.effectiveProfile.slice(0, slash)}),
        detail: keepTurn ? 'it keeps the conversation through the end of this turn' : 'it keeps the conversation before this message, whose text goes in its draft',
      },
      sessionRef: target.sessionRef,
      profile: target.effectiveProfile,
      sourceTitle: target.title,
      paneKey,
      message,
      keepTurn,
    });
  }, [recordNotification]);
  /** The profile a row menu's Duplicate copies: the row's own, else the session's current one. */
  const duplicatedProfile = useCallback((rowTarget: RowMenuTarget): string | undefined => {
    const session = sessions.find(candidate => (candidate.sessionRef ?? candidate.id) === rowTarget.sessionRef);
    const rowProfile = rowTarget.kind === 'profile' ? profileOfViewKey(rowTarget.id) : undefined;
    return rowProfile ?? session?.activeProfile ?? session?.defaultProfile;
  }, [sessions]);
  /** A profile row offers Duplicate only for a catalog profile: the server copies no other. */
  const canDuplicateRow = useCallback((rowTarget: RowMenuTarget) =>
    rowTarget.kind !== 'profile' || isForkableProfile(duplicatedProfile(rowTarget)), [duplicatedProfile]);
  /** Opens the dialog that duplicates a session or profile row. */
  const duplicateRow = useCallback((rowTarget: RowMenuTarget) => {
    if (rowTarget.sessionRef === undefined) return;
    const profile = duplicatedProfile(rowTarget);
    if (rowTarget.kind === 'profile') {
      if (profile === undefined || !isForkableProfile(profile)) return;
      const slash = profile.indexOf('/');
      setPendingFork({
        request: {
          mode: 'duplicate',
          kind: 'profile',
          sourceLabel: rowTarget.label,
          defaultName: forkProfileName(profile, appConfig.fork_session_suffix, Date.now()),
          ...(slash < 0 ? {} : {category: profile.slice(0, slash)}),
        },
        sessionRef: rowTarget.sessionRef,
        profile,
        sourceTitle: rowTarget.label,
        paneKey: rowTarget.id,
      });
      return;
    }
    setPendingFork({
      request: {
        mode: 'duplicate',
        kind: 'session',
        sourceLabel: rowTarget.label,
        defaultName: sessionIdOf(forkSessionRef(rowTarget.sessionRef, appConfig.fork_session_suffix, Date.now())),
      },
      sessionRef: rowTarget.sessionRef,
      profile,
      sourceTitle: rowTarget.label,
      paneKey: rowTarget.id,
    });
  }, [duplicatedProfile]);
  const submitFork = useCallback(async (answer: ForkDialogAnswer) => {
    const pending = pendingFork;
    if (pending === null) return;
    setForkBusy(true);
    const {request, message, keepTurn} = pending;
    try {
      const target: ForkTarget = request.kind === 'profile'
        ? {profile: answer.name, ...(answer.title.trim() === '' ? {} : {title: answer.title})}
        : {session: sessionRefInRootOf(pending.sessionRef, answer.name)};
      const result = await forkSession(
        pending.sessionRef,
        {
          ...target,
          ...(answer.copyState ? {} : {state: 'none' as const}),
          ...(message === undefined ? {} : {messageId: message.id, keepTurn}),
        },
        pending.profile,
      );
      const nextKey = viewKey(result.session, result.profile);
      const text = message !== undefined && keepTurn === false ? userMessageImages(message).text : '';
      if (text !== '') pendingComposerTextRef.current.set(nextKey, text);
      setPendingFork(null);
      setPendingForkView(nextKey);
      refreshSessionsRef.current?.();
      const where = request.kind === 'profile' ? `Profile ${result.profile}` : `Session ${result.session}`;
      recordNotification({
        sessionId: nextKey,
        sessionTitle: request.kind === 'profile' ? pending.sourceTitle : result.session,
        kind: 'info',
        title: request.mode === 'fork' ? 'Conversation forked' : `${request.kind === 'profile' ? 'Profile' : 'Session'} duplicated`,
        message: message === undefined
          ? `${where} holds ${answer.copyState ? `the ${result.turns} turn(s) of the conversation` : 'an empty conversation'}.`
          : keepTurn
            ? `${where} holds the ${result.turns} turn(s) through the end of that turn.`
            : `${where} holds the ${result.turns} turn(s) before the message; its text is in the draft.`,
      });
    } catch (error) {
      recordNotification({
        sessionId: pending.paneKey,
        sessionTitle: pending.sourceTitle,
        kind: 'error',
        title: request.mode === 'fork' ? 'Could not fork the conversation' : `Could not duplicate the ${request.kind}`,
        message: error instanceof Error ? error.message : String(error),
      });
    } finally {
      setForkBusy(false);
    }
  }, [pendingFork, recordNotification]);
  const forkHandlerFor = useCallback((paneKey: string) => {
    let handler = forkHandlersRef.current.get(paneKey);
    if (handler === undefined) {
      handler = (message: MessageRecord, keepTurn: boolean) => {
        forkFromMessage(paneKey, message, keepTurn);
      };
      forkHandlersRef.current.set(paneKey, handler);
    }
    return handler;
  }, [forkFromMessage]);

  /** A list click: the session's own row, following its stored default profile. */
  const selectSession = useCallback(
    (sessionId: string) => {
      activateView(viewKey(sessionId));
    },
    [activateView],
  );

  /**
   * Open a view in an extra pane, keeping the panes already on screen. This is
   * what a row's own control, its menu entry and a modifier-click all call.
   */
  const openViewInPane = useCallback((nextViewKey: string) => {
    hasChosenSessionRef.current = true;
    setIsReadmeShown(false);
    setPanes(current => ensurePane(current, nextViewKey, appConfig.conversation_panes_max));
  }, []);

  /** How many panes the configuration allows, and whether one more fits. */
  const paneLimit = paneCapacity(appConfig.conversation_panes_max);
  const canOpenAnotherPane = canOpenPane(panes, paneLimit);

  /** A click inside a pane makes it the one the composer and actions belong to. */
  const focusViewPane = useCallback((nextViewKey: string) => {
    setPanes(current => focusPane(current, nextViewKey));
  }, []);

  /** Close one pane. The last one stays, so the shell always shows a conversation. */
  const closeViewPane = useCallback((nextViewKey: string) => {
    setPanes(current => closePane(current, nextViewKey));
  }, []);

  /**
   * Scroll the pane row to one pane.
   *
   * Panes share one row that scrolls when even their folded floor does not fit,
   * so a pane the user cannot see is still there. Choosing it in the left
   * window has to scroll the row to it: focusing a pane nobody can look at is
   * exactly the trap the fold exists to remove.
   */
  const revealPaneView = (viewKey: string): void => {
    const pane = [...document.querySelectorAll('[data-pane-key]')].find(
      element => element.getAttribute('data-pane-key') === viewKey,
    );
    pane?.scrollIntoView({inline: 'nearest', block: 'nearest'});
  };

  /**
   * The keyboard route through the panes: Ctrl/Cmd+Alt+Arrow moves focus along
   * the arrangement and Ctrl/Cmd+Alt+W closes the focused pane.
   *
   * Both go through the same pure state transitions the header buttons use, so a
   * pane closed by key falls back to its neighbour exactly as clicking its ✕
   * does, and the last pane cannot be closed from either.
   */
  useEffect(() => {
    if (!appConfig.pane_keyboard_shortcuts_enabled) {
      return;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      const shortcut = paneShortcutFor({
        key: event.key,
        altKey: event.altKey,
        ctrlKey: event.ctrlKey,
        metaKey: event.metaKey,
        shiftKey: event.shiftKey,
      });
      if (shortcut === null) {
        return;
      }
      event.preventDefault();
      if (shortcut === 'close') {
        setPanes(current => closePane(current, current.focusedKey));
        return;
      }
      setPanes(current => focusPane(
        current,
        paneAfterStep(current.keys, current.focusedKey, shortcut === 'next' ? 1 : -1),
      ));
    };
    window.addEventListener('keydown', onKeyDown);
    return () => window.removeEventListener('keydown', onKeyDown);
  }, []);

  // A server-confirmed session list owns which view caches are still useful.
  // Wait for that list, then evict unpinned views and sessions that disappeared.
  // Their next visit can hydrate from the authoritative transcript again.
  useEffect(() => {
    if (!hasLoadedSessionsRef.current) {
      return;
    }
    const knownIds = new Set(sessions.map(session => session.id));
    const prunedPinnedViews = prunePinnedViews(pinnedViews, sessions);
    const retainedPinnedViews = prunedPinnedViews.length === pinnedViews.length
      ? pinnedViews
      : prunedPinnedViews;
    if (retainedPinnedViews !== pinnedViews) {
      setPinnedViews(retainedPinnedViews);
      const nextActiveKey = activeKeyAfterPrune(activeViewKey, retainedPinnedViews, knownIds);
      if (nextActiveKey !== activeViewKey) {
        setActiveViewKey(nextActiveKey);
      }
    }

    const pinnedKeys = new Set(
      retainedPinnedViews.map(view => viewKey(view.sessionRef, view.profile)),
    );
    // A pane whose row disappeared closes; the focused pane falls back to its
    // neighbour, exactly as closing it by hand would. The rows are the rail's own
    // model, so a profile row counts whether or not it was ever pinned.
    const rowKeys = new Set(listRows.map(row => row.key));
    for (const paneKey of panes.keys) {
      rowKeys.add(paneKey);
    }
    setPanes(current => prunePanes(current, rowKeys));
    // Every pane on screen stays warm: its transcript is hydrated and its rows
    // measured, so switching focus does not refetch.
    for (const paneKey of panes.keys) {
      pinnedKeys.add(paneKey);
    }
    const recentKeys = nextRecentViewKeys(recentPinnedViewKeysRef.current, activeViewKey, pinnedKeys);
    recentPinnedViewKeysRef.current = recentKeys;

    // A later visit to an evicted pinned view hydrates from the transcript again.
    const retainedViewKeys = new Set(knownIds);
    for (const key of retainedPinnedViewKeys(
      pinnedKeys,
      recentKeys,
      activeViewKey,
      appConfig.session_view_cache_max,
      runningViewKeys,
    )) {
      retainedViewKeys.add(key);
    }
    const activeSessionRef = sessionRefOfViewKey(activeViewKey);
    if (knownIds.has(activeSessionRef)) {
      retainedViewKeys.add(activeViewKey);
    }
    // The warm-cache cap must not evict a pane: a key outside the retained set
    // has its snapshot load skipped, so the pane stays blank until it is focused.
    const retainedKeysWithPanes = withPaneViewKeys(retainedViewKeys, panes.keys);
    const previousViewKeys = previousViewKeysRef.current;
    previousViewKeysRef.current = retainedKeysWithPanes;
    if (previousViewKeys !== null) {
      forgetViewCaches(removedViewKeys(previousViewKeys, retainedKeysWithPanes));
    }
  }, [activeViewKey, forgetViewCaches, listRows, panes, pinnedViews, runningViewKeys, sessions]);

  useEffect(() => {
    writeStoredViews(appConfig.session_views_storage_key, {views: pinnedViews, activeViewKey});
  }, [activeViewKey, pinnedViews]);

  useEffect(() => {
    writeStoredPanes(appConfig.conversation_panes_storage_key, panes);
  }, [panes]);

  // A pane that leaves the arrangement takes its own drawers with it, so a view
  // opened again later starts with them closed.
  const previousPaneKeysRef = useRef<readonly string[]>(panes.keys);
  useEffect(() => {
    const previous = previousPaneKeysRef.current;
    previousPaneKeysRef.current = panes.keys;
    for (const key of previous) {
      if (!panes.keys.includes(key)) {
        closePaneDrawersFor(key);
        setFrontCompactionInfoViewKey(current => (current === key ? null : current));
        setFrontCompactionModeViewKey(current => (current === key ? null : current));
        setFrontCompactionTarget(current => (current?.viewKey === key ? null : current));
      }
    }
  }, [panes, closePaneDrawersFor]);

  // The delete-run workflow is armed in one pane at a time: it turns that pane's
  // transcript into selection mode, so switching away drops it rather than
  // leaving a selection mode without a pane that shows it.
  useEffect(() => {
    setFrontCompactionInfoViewKey(null);
    setFrontCompactionTarget(null);
    setFrontCompactionModeViewKey(null);
    setFrontCompactionError(null);
  }, [activeProfile, activeViewKey]);

  useEffect(() => {
    const previous = activeViewRef.current;
    activeViewRef.current = {viewKey: activeViewKey, ref: activeSessionRef, profile: activeProfile};
    if (
      previous.ref !== activeSessionRef ||
      previous.viewKey !== activeViewKey ||
      previous.profile !== activeProfile
    ) {
      // The list is revalidated in full on a switch — a run detached on the way
      // here may have been dropped from this client's copy of that session. The
      // view's own snapshot keeps its etag, which already covers run state.
      sessionsEtagRef.current = undefined;
    }
    activeSessionIdRef.current = activeSessionId;
    activeViewKeyRef.current = activeViewKey;
    activeProfileRef.current = activeProfile;
    // Switching to a session that has a run in flight must attach at once: the
    // transcript of that session is stale until the fresh snapshot arrives.
    refreshSessionsRef.current?.();
  }, [activeProfile, activeSessionId, activeSessionRef, activeViewKey]);

  useEffect(() => {
    activeSessionEntryRef.current = activeSession;
  }, [activeSession]);

  useEffect(() => {
    let cancelled = false;
    const lifecycle = transcriptLifecycleRef.current!;
    const sessionRefreshController = new AbortController();
    const transcriptRefreshController = new AbortController();
    // The transcript of the session being viewed, fetched separately from the
    // list because only one transcript is ever needed at a time.
    // The block is fetched only when the snapshot's reference names a copy other
    // than the one being held: it is static between compactions, so a committed
    // step never re-downloads it.
    const prepareHistory = async (
      sessionRef: string,
      uiId: string,
      reference: SessionSnapshot['history'],
      profile: string | undefined,
      signal: AbortSignal,
      isStillCurrent: () => boolean,
    ): Promise<{ok: boolean; commitHistory?: () => void}> => {
      const resetEpoch = transcriptResetEpochRef.current.get(uiId) ?? 0;
      const held = historyBlockFor(historyBlocksRef.current, uiId);
      if (reference === undefined) {
        // A page: the caller already holds the block, and it is not restated.
        return {ok: true};
      }
      if (reference.etag === null) {
        // The snapshot says there is no block. Defer the cache write until the
        // ticket is verified and applied so stale snapshots never write history.
        return {
          ok: true,
          commitHistory: () => {
            if ((transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch) {
              return;
            }
            updateHistoryBlocks(blocks => putHistoryBlock(blocks, uiId, {etag: null, messages: []}));
          },
        };
      }
      if (held !== undefined && held.etag === reference.etag) {
        return {ok: true};
      }
      const result = await fetchSessionHistory(sessionRef, held?.etag ?? undefined, profile, signal);
      if (
        cancelled ||
        !isStillCurrent() ||
        (transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch
      ) {
        return {ok: false};
      }
      if (result.kind === 'ok') {
        const next = {etag: reference.etag, messages: result.value.messages};
        return {
          ok: true,
          commitHistory: () => {
            if ((transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch) {
              return;
            }
            updateHistoryBlocks(blocks => putHistoryBlock(blocks, uiId, next));
          },
        };
      }
      if (result.kind === 'not-modified' && held !== undefined) {
        const next = {...held, etag: reference.etag};
        return {
          ok: true,
          commitHistory: () => {
            if ((transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch) {
              return;
            }
            updateHistoryBlocks(blocks => putHistoryBlock(blocks, uiId, next));
          },
        };
      }
      return {ok: false};
    };

    // Every visible pane hydrates its own transcript, so the pending requests are
    // kept per view: a coalesced tick loads each of them once.
    const requestedTranscripts = new Map<string, {
      sessionRef: string;
      uiId: string;
      profile: string | undefined;
    }>();
    const transcriptRefresh = createCoalescedRefresh(
      () =>
        // One view's failing snapshot or history must not starve the other
        // retained views queued in the same drain.
        drainRequestedTranscripts(
          requestedTranscripts,
          request => loadTranscriptSnapshot(request, () => cancelled),
          {
            isCancelled: () => cancelled,
            onError: (error, request) => {
              console.warn(`Unable to load the session transcript for ${request.uiId}:`, error);
            },
          },
        ),
      error => {
        if (!cancelled) {
          console.warn('Unable to load the session transcript:', error);
        }
      },
    );

    async function loadTranscriptSnapshot(
      request: {sessionRef: string; uiId: string; profile: string | undefined},
      isCancelled: () => boolean,
    ): Promise<void> {
      const {sessionRef, uiId, profile} = request;
      const resetEpoch = transcriptResetEpochRef.current.get(uiId) ?? 0;
      await executeTranscriptSnapshot({
        lifecycle,
        viewKey: uiId,
        isCancelled: () => isCancelled() || cancelled,
        fetchSnapshot: etag =>
          fetchSession(sessionRef, {
            etag,
            ...(profile === undefined ? {} : {profile}),
            signal: transcriptRefreshController.signal,
          }),
        prepareHistory: (snapshot, isStillCurrent) =>
          prepareHistory(
            sessionRef,
            uiId,
            snapshot.history,
            profile,
            transcriptRefreshController.signal,
            () =>
              isStillCurrent() &&
              (transcriptResetEpochRef.current.get(uiId) ?? 0) === resetEpoch,
          ),
        commitSnapshot: (snapshot, applyResult, ticket, commitHistory) => {
          if (
            cancelled ||
            isCancelled() ||
            (transcriptResetEpochRef.current.get(uiId) ?? 0) !== resetEpoch ||
            !applyResult.allowApply
          ) {
            return;
          }
          commitHistory?.();
          const messages = applyHydrated(uiId, snapshot.messages ?? []);
          // The canonical rows and the pending overlays they retire are published together or not at all.
          const isPublished = createPublicationDecision(() => lifecycle.isAppliedSnapshotCurrent(ticket));
          setThreads(current => {
            if (!isPublished()) {
              return current;
            }
            const previous = current[uiId];
            // Reuse the existing array when the payload is structurally
            // identical: a new identity re-renders every row of that thread.
            if (previous !== undefined && deepEqual(previous, messages)) {
              return current;
            }
            return {...current, [uiId]: messages};
          });
          lifecycle.reconcilePendingSnapshot(ticket, applyResult, messages, isPublished);
          // The same publication decides the assistant handoff: an ended run's live message goes only once
          // these canonical rows are actually published and cover it or follow its confirmed server end.
          const terminal = lifecycle.getViewState(uiId)?.lastTerminal;
          setAssistantPresentationByView(current =>
            applyAssistantPresentationOp(current, {
              kind: 'canonical',
              viewKey: uiId,
              messages,
              ...(terminal === undefined
                ? {}
                : {
                    terminal: {
                      attemptId: terminal.attemptId,
                      outcome: terminal.outcome,
                      retainPartialContent: terminal.retainPartialContent,
                    },
                  }),
              satisfiesServerEndBarrier: applyResult.satisfiesServerEndBarrier,
              isPublished,
            }),
          );
          if (snapshot.page !== undefined) {
            const page = snapshot.page;
            setSessionPages(current => {
              if (!lifecycle.isAppliedSnapshotCurrent(ticket)) {
                return current;
              }
              return {...current, [uiId]: page};
            });
          }
          setSessionFailures(current => {
            if (!lifecycle.isAppliedSnapshotCurrent(ticket)) {
              return current;
            }
            const failures = snapshot.failures ?? [];
            const previous = current[uiId] ?? [];
            if (deepEqual(previous, failures)) {
              return current;
            }
            if (failures.length === 0) {
              return removeViewKeys(current, new Set([uiId]));
            }
            return {...current, [uiId]: failures};
          });
          applyRowSnapshot(uiId, sessionRef, profile, snapshot, ticket);
        },
      });
    }
    const loadTranscript = (sessionRef: string, uiId: string, profile: string | undefined) => {
      requestedTranscripts.set(uiId, {sessionRef, uiId, profile});
      transcriptRefresh.request();
    };
    const requestViewTranscriptRefresh = (targetViewKey: string) => {
      if (cancelled || !previousViewKeysRef.current?.has(targetViewKey)) {
        return;
      }
      const targetSessionRef = sessionRefOfViewKey(targetViewKey);
      if (targetSessionRef.length === 0) {
        return;
      }
      loadTranscript(targetSessionRef, targetViewKey, profileOfViewKey(targetViewKey));
    };
    const enqueueTranscriptLoads = () => {
      if (cancelled) {
        return;
      }
      const view = activeViewRef.current;
      const queued = new Set<string>();
      if (view.ref !== undefined) {
        loadTranscript(view.ref, view.viewKey, view.profile);
        queued.add(view.viewKey);
      }
      // Every pane shows a conversation, so every pane hydrates its own
      // transcript: without this a pane that was never focused stays blank
      // until someone clicks it.
      for (const paneViewKey of paneKeysRef.current) {
        if (queued.has(paneViewKey)) {
          continue;
        }
        const paneSessionRef = sessionRefOfViewKey(paneViewKey);
        if (paneSessionRef.length === 0) {
          continue;
        }
        loadTranscript(paneSessionRef, paneViewKey, profileOfViewKey(paneViewKey));
        queued.add(paneViewKey);
      }
      // Ensure any retained view with an unacknowledged attach/terminal barrier
      // receives its refresh even when it is not the currently focused pane.
      for (const pendingViewKey of lifecycle.viewsNeedingUnconditionalSnapshot()) {
        if (queued.has(pendingViewKey)) {
          continue;
        }
        requestViewTranscriptRefresh(pendingViewKey);
        queued.add(pendingViewKey);
      }
    };

    const refreshSessionList = async () => {
      const resetEpochsAtStart = new Map(transcriptResetEpochRef.current);
      const listGuardsAtStart = new Map<string, ListWriteGuard>();
      for (const key of Object.keys(lifecycle.getState().views)) {
        listGuardsAtStart.set(key, lifecycle.captureListGuard(key));
      }
      const listGuardFor = (uiId: string): ListWriteGuard =>
        listGuardsAtStart.get(uiId) ?? {incarnation: undefined, lastAppliedRequestOrdinal: 0};
      const wasResetDuringRequest = (uiId: string) =>
        (resetEpochsAtStart.get(uiId) ?? 0) !==
        (transcriptResetEpochRef.current.get(uiId) ?? 0);
      try {
        const result = await fetchSessions(sessionsEtagRef.current, sessionRefreshController.signal);
        if (cancelled || result.kind !== 'ok') {
          return;
        }
        hasLoadedSessionsRef.current = true;
        sessionsEtagRef.current = result.etag;
        const view = activeViewRef.current;
        const snapshots = result.value;
        const liveItems = snapshots.map(snapshot => ({snapshot, id: snapshot.id}));
        const activeRunViewKeys = new Set(activeRunViewKeysRef.current);
        const attachedRunViewKeys = new Set(attachedRunViewKeysRef.current);
        const paneKeys = new Set(paneKeysRef.current);
        const activeRunSessionRefs = new Set(
          [...activeRunViewKeys].map(sessionRefOfViewKey),
        );
        setThreads(current => {
          const next = {...current};
          let hasChange = false;
          for (const item of liveItems) {
            if (
              wasResetDuringRequest(item.id) ||
              activeRunViewKeys.has(item.id) ||
              attachedRunViewKeys.has(item.id) ||
              view.viewKey === item.id ||
              paneKeys.has(item.id) ||
              !lifecycle.canApplyListMessages(item.id, listGuardFor(item.id))
            ) {
              // The run's own stream, open pane snapshots, or lifecycle guards own these.
              continue;
            }
            const messages = item.snapshot.messages;
            if (messages === undefined) {
              continue;
            }
            const previous = current[item.id];
            if (previous !== undefined && deepEqual(previous, messages)) {
              continue;
            }
            next[item.id] = messages;
            hasChange = true;
          }
          return hasChange ? next : current;
        });
        setSessions(current => {
          const liveSessions = liveItems.map(item => {
            if (wasResetDuringRequest(item.id)) {
              return current.find(session => session.id === item.id) ??
                sessionFromSnapshot(item.snapshot, item.id);
            }
            if (activeRunSessionRefs.has(item.id)) {
              const existing = current.find(session => session.id === item.id);
              if (existing) {
                // The stream owns the rest of this object, but never the run:
                // without the fresh `turn_id` a detached client cannot attach.
                return withSnapshotRun(existing, item.snapshot);
              }
            }
            return sessionFromSnapshot(item.snapshot, item.id);
          });
          const nextSessions = liveSessions;
          // Same reasoning as the threads above: the poll rebuilds every session
          // object, so keep the previous array when nothing actually changed.
          return deepEqual(current, nextSessions) ? current : nextSessions;
        });
      } finally {
        // Always schedule retained transcript refreshes even if /sessions failed.
        enqueueTranscriptLoads();
      }
    };
    const sessionRefresh = createCoalescedRefresh(refreshSessionList, error => {
      if (!cancelled) {
        console.warn('Unable to load configured sessions:', error);
      }
    });
    const loadSessions = () => sessionRefresh.request();

    refreshSessionsRef.current = loadSessions;
    requestTranscriptRefreshRef.current = requestViewTranscriptRefresh;
    for (const pendingViewKey of lifecycle.viewsNeedingUnconditionalSnapshot()) {
      requestViewTranscriptRefresh(pendingViewKey);
    }
    loadSessions();
    // While this client streams a run, the stream already carries every commit,
    // so the transcript only needs to catch up occasionally. The session poll is
    // different: it is the backstop that recognizes a run finishing when the
    // stream goes quiet, so it keeps the fast cadence while a run is believed
    // active — `session_refresh_interval_ms_streaming` is that cadence.
    const refreshInterval = isRunning
      ? appConfig.session_refresh_interval_ms_streaming
      : appConfig.session_refresh_interval_ms;
    const refreshTimer = window.setInterval(loadSessions, refreshInterval);
    return () => {
      cancelled = true;
      sessionRefresh.dispose();
      transcriptRefresh.dispose();
      sessionRefreshController.abort();
      transcriptRefreshController.abort();
      refreshSessionsRef.current = null;
      requestTranscriptRefreshRef.current = null;
      window.clearInterval(refreshTimer);
    };
  }, [applyHydrated, applyRowSnapshot, isRunning, updateHistoryBlocks]);

  // The active session carries the run the server is executing, so a page that
  // reloads mid-run attaches as soon as the session list has settled instead of
  // waiting for the next poll.
  useEffect(() => {
    const run = rowRunStatus(activeRow, activeSession);
    if (run === undefined || run.status !== 'running') {
      if (attachedTurnRefs.current.has(activeViewKey) && !runAbortRefs.current.has(activeViewKey)) {
        attachedTurnRefs.current.delete(activeViewKey);
      }
      return;
    }
    if (activeSession?.sessionRef === undefined) {
      return;
    }
    attachToRun(
      activeViewKey,
      activeSession.sessionRef,
      run.turn_id,
      activeRowSession.title,
      activeProfile,
      activeRowSession,
    );
  }, [activeProfile, activeRowSession, activeSession, activeRow, activeViewKey, attachToRun]);

  /**
   * The stream is the fast path to completion; the poll is the backstop.
   *
   * A connection that stops delivering frames — a sleeping laptop, a dropped
   * network — neither errors nor ends, so the stream promise stays pending and
   * the composer would stay blocked until a reload. A session snapshot names the
   * run it reports by turn, so a fresh one that says this client's own turn has
   * finished is authoritative: drop the local run rather than wait for a stream
   * that may never speak again. The committed transcript takes over.
   */
  useEffect(() => {
    let endedAny = false;
    const serverRunFor = (viewKeyEntry: string) => {
      const targetSessionRef = sessionRefOfViewKey(viewKeyEntry);
      const targetProfile = profileOfViewKey(viewKeyEntry);
      const row =
        listRows.find(candidate => candidate.key === viewKeyEntry) ??
        {
          key: viewKeyEntry,
          sessionRef: targetSessionRef,
          ...(targetProfile === undefined ? {} : {profile: targetProfile}),
          label: '',
        };
      const session = sessions.find(candidate => candidate.id === targetSessionRef);
      return (
        rowRunStatus(row, session) ??
        (targetProfile === undefined ? undefined : rowSessions[viewKeyEntry]?.run)
      );
    };
    const ended = planQuietStreamTerminals(activeRunTurnRefs.current.entries(), serverRunFor);
    for (const terminal of ended) {
      detachRun(terminal.viewKey, {
        turnId: terminal.turnId,
        outcome: terminal.outcome,
        retainPartialContent: terminal.retainPartialContent,
        serverEnded: terminal.serverEnded,
      });
      endedAny = true;
    }
    // A run that ended here only locally (detach, cleanup, accepted stop, failed request) is
    // confirmed once the same poll reports its turn terminal; the lifecycle then asks for the
    // post-confirmation snapshot through the existing refresh path.
    const lifecycle = transcriptLifecycleRef.current;
    if (lifecycle !== null) {
      for (const [viewKeyEntry, turnId] of planServerEndConfirmations(
        lifecycle.unconfirmedServerEndTurns(),
        serverRunFor,
      )) {
        lifecycle.confirmRunServerEnd(viewKeyEntry, turnId);
      }
    }
    if (endedAny) {
      refreshSessionsRef.current?.();
    }
    // `runningViewKeys`: a run that just ended locally is checked against the poll already held.
  }, [activeRow, activeSession, activeViewKey, detachRun, listRows, rowSessions, runningViewKeys, sessions]);

  useEffect(() => {
    return () => {
      for (const controller of runAbortRefs.current.values()) {
        controller.abort();
      }
      runAbortRefs.current.clear();
    };
  }, []);

  /**
   * Dev builds watch the composer's DOM for edits React did not make — the
   * divergence report 0005 ends in a blank page. The evidence goes to the
   * notifications, which outlive a tab the crash would otherwise empty.
   */
  useEffect(() => {
    if (!shouldInstallDesyncWatch(appConfig.composer_desync_watch)) {
      return;
    }
    const dispose = installDesyncWatch();
    const onDesync = (event: Event) => {
      const desync = (event as CustomEvent<ComposerDesync>).detail;
      recordNotification({
        sessionId: activeViewKeyRef.current,
        sessionTitle: 'Composer',
        kind: 'error',
        title: 'Composer DOM desync (dev)',
        message: describeDesync(desync),
      });
    };
    window.addEventListener(COMPOSER_DESYNC_EVENT, onDesync);
    return () => {
      window.removeEventListener(COMPOSER_DESYNC_EVENT, onDesync);
      dispose();
    };
  }, [recordNotification]);

  /** A contained composer crash is evidence too: record it where the others are. */
  const reportComposerError = useCallback(
    (error: unknown) => {
      recordNotification({
        sessionId: activeViewKeyRef.current,
        sessionTitle: 'Composer',
        kind: 'error',
        title: 'The composer was replaced after an error',
        message: error instanceof Error ? error.message : String(error),
      });
    },
    [recordNotification],
  );


  /**
   * Both destructive conversation actions are refused while a run, a
   * compaction or a settings write is in flight — the conditions the two
   * toolbar buttons used to carry, now shared by the menu's items so the pair
   * cannot drift apart.
   */
  const isDestructiveActionDisabled =
    isRunning ||
    isCompactionInProgress ||
    isModelDefaultUpdating ||
    resettingViewKey !== null ||
    frontCompactingViewKey !== null;
  /**
   * Writes a pane's model default. The pane is its own target: the same control
   * in two panes must not write one profile's choice into the other.
   */
  const saveModelDefault = async (
    choice: RunModelChoice,
    target: {
      viewKey: string;
      sessionRef: string | undefined;
      profile: string | undefined;
      title: string;
      session: Session | undefined;
    },
  ) => {
    const sessionRef = target.sessionRef;
    if (sessionRef === undefined || isModelDefaultUpdating) {
      return;
    }
    setIsModelDefaultUpdating(true);
    try {
      await updateSessionProfileModelDefault(
        sessionRef,
        formatRunModel(choice.modelId, choice.effort),
        target.profile ?? undefined,
        modelDefaultIfMatch(target.session, target.profile),
      );
      refreshSessionsRef.current?.();
    } catch (error) {
      if (error instanceof SettingsRequestError && error.isConflict) {
        // Another tab or an editor changed the profile: show its current models and let the
        // user choose again rather than writing over that change.
        refreshSessionsRef.current?.();
        recordNotification({
          sessionId: sessionRefOfViewKey(target.viewKey),
          sessionTitle: target.title,
          kind: 'info',
          title: 'Model not changed',
          message: `The profile was changed elsewhere; its models were reloaded. Pick the model again. (${error.message})`,
        });
        return;
      }
      recordNotification({
        sessionId: sessionRefOfViewKey(target.viewKey),
        sessionTitle: target.title,
        kind: 'error',
        title: 'Model change failed',
        message: error instanceof Error ? error.message : String(error),
      });
    } finally {
      setIsModelDefaultUpdating(false);
    }
  };

  /**
   * Runs a `/` command the way its toolbar button does; a busy session refuses it
   * with a notice. The command acts on the pane it was typed in, and a command
   * pressed twice collapses the drawer it opened rather than showing it again.
   */
  const runSlashCommand = (viewKey: string, name: SlashCommandName) => {
    const pane = paneView(viewKey);
    if (isDestructiveActionDisabled) {
      recordNotification({
        sessionId: sessionRefOfViewKey(viewKey),
        sessionTitle: pane.label,
        kind: 'info',
        title: `/${name} is unavailable`,
        message: 'Wait for the run, compaction or settings change in progress to finish.',
      });
      return;
    }
    if (name === 'plan') {
      // The composer switches plan mode itself; it never reaches the app.
      return;
    }
    if (name === 'compact') {
      if (pane.session !== undefined) {
        void compactSessionFor(actionTargetOf(pane, pane.session));
      }
      return;
    }
    if (name === 'state') {
      pressStateContextDrawer(viewKey);
    } else {
      pressResetDrawer(viewKey);
    }
  };
  const reportSlashError = (viewKey: string, message: string) => {
    const pane = paneView(viewKey);
    recordNotification({
      sessionId: sessionRefOfViewKey(viewKey),
      sessionTitle: pane.label,
      kind: 'error',
      title: 'Slash menu item not inserted',
      message,
    });
  };

  // The README stands in for a conversation nobody has chosen yet. Once several
  // conversations share the screen the user has chosen, so no pane gives way to it.
  const readmeInPane = isReadmeShown && panes.keys.length === 1;
  /**
   * The question a view's own run is waiting on.
   *
   * Each pane answers its own: a background run that asks for a draft answer must be
   * answerable where it is, not only once its pane is focused. The state of
   * answering — submitting, extending, error — is per view for the same reason.
   */
  const interactionDrawerFor = (target: {viewKey: string; session: Session | undefined; title: string}) => {
    const interactionState = runInteractionStatesByView[target.viewKey];
    const interaction = interactionState?.received
      ? interactionState.pending
      : runningViewKeys.has(target.viewKey)
        ? assistantPresentationByView[target.viewKey]?.message?.pending
        : undefined;
    if (interaction === undefined) {
      return undefined;
    }
    const ui = interactionUiByView[target.viewKey];
    const shared = {
      pending: interaction,
      isSubmitting: ui?.answeringInteractionId === interaction.id,
      isExtending: ui?.extendingInteractionId === interaction.id,
      error: ui?.error ?? null,
      reasonMaxLength: appConfig.interaction_reason_max_length,
      deadlineTickMs: appConfig.interaction_deadline_tick_ms,
      onAnswer: (body: {decision: DraftDecision; draft?: unknown; reason?: string}) =>
        answerInteraction(target, interaction, body),
      onExtend: () => extendInteraction(target, interaction),
    };
    return <DraftRequestDrawer {...shared} />;
  };
  /**
   * The drawers a pane's destructive controls open: state context, the two
   * conversation actions, the reset confirmation and the delete-run workflow.
   *
   * Each is built from its own pane and gated on that pane's view key, so a
   * confirmation stays in the pane that asked for it and its buttons act on that
   * pane's conversation, whichever pane holds focus.
   */
  submitMessageRef.current = submitMessage;
  /**
   * The async wait conversation a pane shows on its right edge.
   *
   * It is not a composer drawer: the transcript's stop icon opens it, and the
   * pane's own panel slot (see `right-panel.ts`) is where it lives. The box
   * holds the thread, the draft and the submit state; this hands the pane those
   * values and the endpoints behind its buttons, so a wait opened in one pane
   * sends to that pane's view.
   */
  const waitPanelViewFor = (target: {
    viewKey: string;
    session: Session | undefined;
    label: string;
    isRunning: boolean;
  }): WaitPanelView | undefined => {
    const box = waitBoxByView[target.viewKey];
    if (box === undefined || !box.isOpen) {
      return undefined;
    }
    const waitControls = waitControlsByView[target.viewKey];
    const activeWait = resolveActiveWaitForBox(box, waitControls);
    return {
      box,
      activeWait,
      callMessages: box.callId === undefined
        ? undefined
        : waitControls?.call_messages?.[box.callId] ?? activeWait?.messages,
      onChangeDraft: value => setWaitBoxDraft(target.viewKey, value),
      onSubmitRelease: waitId =>
        releaseWaitForView({...target, title: target.label}, waitId),
      onSubmitSteer: () => steerWaitForView({...target, title: target.label}),
      attentionSeq: box.seenReplySeq,
    };
  };
  const paneCommandDrawer = (pane: ReturnType<typeof paneView>): ReactNode => {
    if (pane.session === undefined) {
      return undefined;
    }
    const target = actionTargetOf(pane, pane.session);
    const settings = pane.frontCompactionSettings;
    const isResettingHere = resettingViewKey === pane.viewKey;
    const isFrontCompactingHere = frontCompactingViewKey === pane.viewKey;
    const isFrontCompactionWorkflowOpenHere =
      frontCompactionModeViewKey === pane.viewKey ||
      frontCompactionInfoViewKey === pane.viewKey ||
      frontCompactionTarget?.viewKey === pane.viewKey;
    const isDestructiveDisabled =
      pane.isRunning ||
      isCompactionInProgress ||
      isModelDefaultUpdating ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null;
    return (
        hasPaneDrawer(stateContextDrawers, pane.viewKey) ? (
          <StateContextDrawer
            isDisabled={isDestructiveDisabled}
            previewMaxHeightPx={appConfig.state_context_preview_max_height_px}
            onPreview={prompt => requestStateContext(prompt, true, target)}
            onWrite={prompt => requestStateContext(prompt, false, target)}
            onClose={() => setStateContextDrawers(current => closePaneDrawer(current, pane.viewKey))}
            onLateError={message => recordNotification({
              sessionId: sessionRefOfViewKey(pane.viewKey),
              sessionTitle: pane.label,
              kind: 'error',
              title: 'State context failed',
              message,
            })}
          />
        ) : hasPaneDrawer(actionsDrawers, pane.viewKey) ? (
          <ChatComposerDrawer>
            <VStack gap={1} width="100%">
              <Text type="supporting" color="secondary">
                Both actions change data in this profile row, and each asks for confirmation before it runs. Other profile rows, model settings and your unsent draft are untouched.
              </Text>
              <HStack align="center" gap={1}>
                {frontCompactionSettings.enabled ? (
                  <Button
                    label={
                      !isFrontCompactionWorkflowOpenHere
                        ? 'Delete a run'
                        : pane.isFrontCompactionSelectionMode
                          ? 'Exit delete-run selection'
                          : 'Cancel delete-run workflow'
                    }
                    icon={<Icon icon={FrontCompactionIcon} size="sm" />}
                    variant="destructive"
                    size="sm"
                    isDisabled={isDestructiveDisabled}
                    onClick={() => {
                      closePaneDrawersFor(pane.viewKey);
                      setFrontCompactionError(null);
                      if (isFrontCompactionWorkflowOpenHere) {
                        setFrontCompactionInfoViewKey(null);
                        setFrontCompactionModeViewKey(null);
                        setFrontCompactionTarget(null);
                        return;
                      }
                      setFrontCompactionInfoViewKey(pane.viewKey);
                      setFrontCompactionModeViewKey(null);
                      setFrontCompactionTarget(null);
                    }}
                  />
                ) : null}
                <Button
                  label="Reset conversation"
                  icon={<Icon icon={ResetChatIcon} size="sm" />}
                  variant="destructive"
                  size="sm"
                  isDisabled={isDestructiveDisabled}
                  onClick={() => pressResetDrawer(pane.viewKey)}
                />
                <Button
                  label="Cancel"
                  variant="ghost"
                  size="sm"
                  onClick={() => setActionsDrawers(current => closePaneDrawer(current, pane.viewKey))}
                />
              </HStack>
            </VStack>
          </ChatComposerDrawer>
        ) : hasPaneDrawer(resetDrawers, pane.viewKey) ? (
          <ChatComposerDrawer>
            <VStack gap={1} width="100%">
              <Text type="supporting" color="secondary">
                This permanently clears the messages, compacted history, recovery archives, and transcript caches and backups for this profile row. Other profile rows, model settings, and your unsent draft are unchanged.
              </Text>
              {resetErrorByView[pane.viewKey] !== undefined ? (
                <Text type="supporting" color="secondary">{resetErrorByView[pane.viewKey]}</Text>
              ) : null}
              <HStack align="center" gap={1}>
                <Button
                  label="Cancel"
                  variant="ghost"
                  size="sm"
                  isDisabled={isResettingHere}
                  onClick={() => setResetDrawers(current => closePaneDrawer(current, pane.viewKey))}
                />
                <Button
                  label="Reset chat"
                  variant="destructive"
                  size="sm"
                  isLoading={isResettingHere}
                  isDisabled={
                    !pane.isLive ||
                    pane.sessionRef === undefined ||
                    pane.isRunning ||
                    isCompactionInProgress ||
                    isModelDefaultUpdating ||
                    frontCompactingViewKey !== null
                  }
                  onClick={() => void resetSessionFor(target)}
                />
              </HStack>
            </VStack>
          </ChatComposerDrawer>
        ) : frontCompactionInfoViewKey === pane.viewKey ? (
          <ChatComposerDrawer>
            <VStack gap={1} width="100%">
              <Text type="supporting" color="secondary">
                Choose a user message in this profile row's active transcript. Selecting one opens a confirmation to remove that provider run and all later active messages. Compacted backup history is read-only and cannot be selected.
              </Text>
              <HStack align="center" gap={1}>
                <Button
                  label="Cancel"
                  variant="ghost"
                  size="sm"
                  onClick={() => setFrontCompactionInfoViewKey(null)}
                />
                <Button
                  label="Select a user message"
                  variant="secondary"
                  size="sm"
                  isDisabled={
                    !pane.isLive ||
                    pane.sessionRef === undefined ||
                    !settings.enabled ||
                    pane.isRunning ||
                    isCompactionInProgress ||
                    isModelDefaultUpdating ||
                    resettingViewKey !== null ||
                    frontCompactingViewKey !== null
                  }
                  onClick={() => {
                    setFrontCompactionInfoViewKey(null);
                    setFrontCompactionModeViewKey(pane.viewKey);
                    setFrontCompactionError(null);
                  }}
                />
              </HStack>
            </VStack>
          </ChatComposerDrawer>
        ) : frontCompactionTarget !== null && frontCompactionTarget.viewKey === pane.viewKey ? (
          <ChatComposerDrawer>
            <VStack gap={1} width="100%">
              <Text type="supporting" color="secondary">
                This removes the provider run containing the selected user message and every later active message from this profile row only. Compacted backup history is read-only and cannot be selected here.
              </Text>
              {settings.delete_mode === 'recoverable' ? (
                <Text type="supporting" color="secondary">
                  A dated JSONL archive will be saved outside the active transcript before removal.
                </Text>
              ) : (
                <Text type="supporting" color="secondary">
                  No recovery archive will be created.
                </Text>
              )}
              {frontCompactionError ? (
                <Text type="supporting" color="secondary">{frontCompactionError}</Text>
              ) : null}
              <HStack align="center" gap={1}>
                <Button
                  label="Cancel"
                  variant="ghost"
                  size="sm"
                  isDisabled={isFrontCompactingHere}
                  onClick={() => {
                    setFrontCompactionTarget(null);
                    setFrontCompactionError(null);
                  }}
                />
                <Button
                  label={settings.delete_mode === 'recoverable'
                    ? 'Archive and delete from here'
                    : 'Delete from here onward'}
                  variant="destructive"
                  size="sm"
                  isLoading={isFrontCompactingHere}
                  isDisabled={
                    !pane.isLive ||
                    pane.sessionRef === undefined ||
                    pane.isRunning ||
                    isCompactionInProgress ||
                    isModelDefaultUpdating ||
                    resettingViewKey !== null ||
                    frontCompactingViewKey !== null
                  }
                  onClick={() => {
                    if (frontCompactionTarget.viewKey === pane.viewKey) {
                      void frontCompactActiveSession(frontCompactionTarget.message, target);
                    }
                  }}
                />
              </HStack>
            </VStack>
          </ChatComposerDrawer>
        ) : null
    );
  };
  /**
   * Every profile of every session, as the session list already offers them.
   *
   * The rows are the list's own, so a profile picked here is a view the app can
   * already open: a session's stored default profile is the session's own row
   * and every other profile its own key. Building keys from the profile names
   * instead would invent a view for the default profile — a second row for the
   * same conversation, one the list does not have.
   */
  const profileDrawerRows = useMemo<ProfileSourceRow[]>(() => allProfileRows(listGroups), [listGroups]);
  /** The views already on screen: their rows are marked and cannot be picked. */
  const paneOpenViewKeys = useMemo(() => new Set(panes.keys), [panes.keys]);
  /**
   * Show another profile in one pane, in place.
   *
   * The profile may sit in this session or in any other: the pane keeps its slot
   * and its width and only its conversation changes, so a profile is reachable
   * without going back to the session list. The drawers that belonged to the old
   * view close with it: they were built for a conversation the pane no longer
   * shows.
   *
   * A view is on screen once. The drawer marks the rows that are already open
   * and does not offer them, so this branch is only a guard for any other caller:
   * a profile another pane already shows takes focus there instead of appearing
   * twice.
   */
  const switchPaneProfile = (pane: ReturnType<typeof paneView>, targetKey: string): void => {
    closePaneDrawersFor(pane.viewKey);
    if (targetKey === pane.viewKey) {
      return;
    }
    setPanes(current =>
      current.keys.includes(targetKey)
        ? focusPane(current, targetKey)
        : replacePaneView(current, pane.viewKey, targetKey),
    );
  };
  /**
   * The read-only drawers a pane's composer opens: the profile list, the model
   * picker and the usage details. Each is built from its own pane and gated on
   * that pane's view key, so opening one in a pane leaves every other pane's
   * drawer alone — and the drawer stays put when focus moves.
   *
   * The profile list offers only what the pane knows: a pick is a change of the
   * conversation this pane shows, never a request to the server, so neither a
   * run in flight nor a rewrite of that session can make it wrong. It stays
   * usable while its own conversation streams — the run keeps going, keyed by
   * session, whether or not a pane is watching it — and a pick from it is the
   * way to stop watching one conversation and follow another. The model picker
   * and the rest keep their guards: those change a stored setting.
   */
  const paneInfoDrawer = (pane: ReturnType<typeof paneView>): ReactNode => {
    if (pane.session === undefined) {
      return undefined;
    }
    if (hasPaneDrawer(profileDrawers, pane.viewKey)) {
      return (
        <ProfileDrawer
          rows={profileDrawerRows}
          selectedKey={pane.viewKey}
          openViewKeys={paneOpenViewKeys}
          isDisabled={pane.sessionRef === undefined}
          onChange={targetKey => switchPaneProfile(pane, targetKey)}
        />
      );
    }
    if (hasPaneDrawer(modelDrawers, pane.viewKey)) {
      return (
        <ModelDrawer
          sessionName={pane.label}
          options={modelOptionsForSession(pane.session)}
          selectedModelId={pane.modelChoice?.option?.id}
          selectedEffort={pane.modelChoice?.effort}
          fault={modelFaultOf(pane.session)}
          isDisabled={
            pane.sessionRef === undefined ||
            pane.isRunning ||
            isCompactionInProgress ||
            isModelDefaultUpdating ||
            resettingViewKey !== null ||
            frontCompactingViewKey !== null
          }
          onChange={choice =>
            void saveModelDefault(choice, {
              viewKey: pane.viewKey,
              sessionRef: pane.sessionRef,
              profile: pane.profile,
              title: pane.label,
              session: pane.session,
            })}
        />
      );
    }
    if (hasPaneDrawer(usageDrawers, pane.viewKey)) {
      return <UsageDetailsDrawer sessionName={pane.label} usage={pane.session.usage} />;
    }
    return undefined;
  };
  /**
   * The drawer a pane's composer shows, from that pane's own state alone.
   *
   * A question its run is waiting on comes first, then the pane's destructive
   * drawers, then its read-only info drawer. Every pane builds this for itself,
   * so a drawer never moves to another pane and none of them closes when focus
   * moves.
   */
  const paneComposerChrome = (pane: ReturnType<typeof paneView>): ReactNode =>
    interactionDrawerFor({viewKey: pane.viewKey, session: pane.session, title: pane.label}) ??
    paneCommandDrawer(pane) ??
    paneInfoDrawer(pane);
  /**
   * What a pane's composer controls can be asked to do.
   *
   * Every drawer is a set of view keys, so a control acts on the pane it was
   * clicked in and nothing has to wait for a focus change first. The model picker
   * and the usage details share a pane's drawer slot: opening one closes that
   * pane's other, and only that pane's.
   */
  const runPaneCommand = (kind: PaneCommandKind, viewKey: string): void => {
    switch (kind) {
      case 'profile':
        // The three info drawers share a pane's drawer slot: opening one closes
        // that pane's other two, and only that pane's.
        setModelDrawers(current => closePaneDrawer(current, viewKey));
        setUsageDrawers(current => closePaneDrawer(current, viewKey));
        setProfileDrawers(current => togglePaneDrawer(current, viewKey));
        return;
      case 'model':
        setProfileDrawers(current => closePaneDrawer(current, viewKey));
        setUsageDrawers(current => closePaneDrawer(current, viewKey));
        setModelDrawers(current => togglePaneDrawer(current, viewKey));
        return;
      case 'usage':
        setModelDrawers(current => closePaneDrawer(current, viewKey));
        setProfileDrawers(current => closePaneDrawer(current, viewKey));
        setUsageDrawers(current => togglePaneDrawer(current, viewKey));
        return;
      case 'stateContext':
        pressStateContextDrawer(viewKey);
        return;
      case 'conversationActions':
        pressConversationActionsDrawer(viewKey);
        return;
      case 'compact': {
        const pane = paneView(viewKey);
        if (pane.session !== undefined) {
          void compactSessionFor(actionTargetOf(pane, pane.session));
        }
        return;
      }
    }
  };
  /** A pane's control runs its own command; clicking it never acts on another pane. */
  const requestPaneCommand = (viewKey: string, kind: PaneCommandKind): void => {
    focusViewPane(viewKey);
    runPaneCommand(kind, viewKey);
  };

  /** From the composer element: headerContextActions, for one pane. */
  const composerHeaderActions = (pane: ReturnType<typeof paneView>) => {
    if (readmeInPane || !pane.isLive || pane.sessionRef === undefined) {
      return undefined;
    }
    const isBlocked =
      pane.isRunning ||
      isCompactionInProgress ||
      isModelDefaultUpdating ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null;
    // The trigger shows its own pane's drawers, so a pane that is not focused
    // still shows that its actions or reset confirmation is open.
    const isActionsOpen =
      hasPaneDrawer(actionsDrawers, pane.viewKey) ||
      hasPaneDrawer(resetDrawers, pane.viewKey) ||
      frontCompactionModeViewKey === pane.viewKey ||
      frontCompactionInfoViewKey === pane.viewKey ||
      frontCompactionTarget?.viewKey === pane.viewKey;
    return (
      <>
        {/*
         * The two destructive actions share one trigger, and the row's right
         * end holds the compaction control first, then that trigger, then the
         * run inspector. The trigger wears the warning glyph — the icon set
         * ships no delete/trash icon — and each action still asks for
         * confirmation in the composer drawer.
         */}
        <IconButton
          label={pane.isCompacting ? 'Compacting conversation history' : 'Compact conversation history'}
          icon={<Icon icon="arrowsUpDown" size="sm" />}
          variant="ghost"
          size="sm"
          isDisabled={isBlocked}
          onClick={() => requestPaneCommand(pane.viewKey, 'compact')}
        />
        <IconButton
          label="Conversation actions"
          tooltip="Reset this conversation or delete a run"
          icon={<Icon icon="warning" size="sm" />}
          variant={isActionsOpen ? 'secondary' : 'ghost'}
          size="sm"
          isDisabled={isBlocked}
          onClick={() => requestPaneCommand(pane.viewKey, 'conversationActions')}
        />
      </>
    );
  };
  /** From the composer element: toolbarActions. */
  /** From the composer element: toolbarActions, for one pane. */
  const composerToolbar = (pane: ReturnType<typeof paneView>) => {
    if (readmeInPane) {
      return undefined;
    }
    const options = pane.session === undefined ? [] : modelOptionsForSession(pane.session);
    const choice = pane.modelChoice;
    const isBlocked =
      pane.isRunning ||
      isCompactionInProgress ||
      isModelDefaultUpdating ||
      resettingViewKey !== null ||
      frontCompactingViewKey !== null;
    // Each icon shows its own pane's drawer, whatever pane holds focus.
    const isProfileOpenHere = hasPaneDrawer(profileDrawers, pane.viewKey);
    const isModelOpenHere = hasPaneDrawer(modelDrawers, pane.viewKey);
    const isUsageOpenHere = hasPaneDrawer(usageDrawers, pane.viewKey);
    const isStateContextOpenHere = hasPaneDrawer(stateContextDrawers, pane.viewKey);
    return (
        <HStack align="center" gap={1}>
          {hasProfileToSwitchTo(profileDrawerRows, pane.viewKey) ? (
            <IconButton
              label="Profile"
              tooltip={
                pane.profile === undefined
                  ? 'Switch this conversation to another profile'
                  : `Current profile: ${pane.profile}`
              }
              icon={<Icon icon="app:profile" size="sm" />}
              variant={isProfileOpenHere ? 'secondary' : 'ghost'}
              size="sm"
              onClick={() => requestPaneCommand(pane.viewKey, 'profile')}
            />
          ) : null}
          {options.length > 0 ? (
            <IconButton
              label="Model"
              tooltip={
                choice?.option === undefined
                  ? modelFaultOf(pane.session) === undefined
                    ? 'Select a model'
                    : 'Choose a model: the configured one cannot be used'
                  : `Current model: ${choice.option.id}`
              }
              icon={<Icon icon="app:model" size="sm" />}
              variant={isModelOpenHere ? 'secondary' : 'ghost'}
              size="sm"
              onClick={() => requestPaneCommand(pane.viewKey, 'model')}
            />
          ) : null}
          <IconButton
            label={isUsageOpenHere ? 'Hide usage details' : 'Show usage details'}
            icon={<Icon icon="info" size="sm" />}
            variant="ghost"
            size="sm"
            onClick={() => requestPaneCommand(pane.viewKey, 'usage')}
          />
          {pane.isLive && pane.sessionRef !== undefined && (
            <IconButton
              label="State context"
              tooltip="Write a state-context block with your own prompt"
              icon={<Icon icon={StateContextIcon} size="sm" />}
              variant={isStateContextOpenHere ? 'secondary' : 'ghost'}
              size="sm"
              isDisabled={isBlocked}
              onClick={() => requestPaneCommand(pane.viewKey, 'stateContext')}
            />
          )}
        </HStack>
      );
  };
  /** From the composer element: footerNote. */
  const composerFooter = (
        <HStack align="center" gap={2}>
          <Text type="supporting" color="secondary">
            {appConfig.composer_markdown_shortcuts
              ? 'Enter to send · Shift+Enter for a new line · Ctrl/⌘B, I, E, K to format'
              : 'Enter to send · Shift+Enter for a new line'}
          </Text>
        </HStack>
  );
  /**
   * Everything one pane derives from its own view key.
   *
   * This mirrors the active-view values above instead of replacing them: the
   * shell (rail, right panel, notifications) still reads the focused view, and a
   * pane never reads another pane's run.
   */
  const paneView = (key: string) => {
    const row = listRows.find(candidate => candidate.key === key);
    const sessionRef = sessionRefOfViewKey(key);
    // The session record carries the per-profile run states; the pinned row's own
    // record carries its transcript facts. App reads run state from the session.
    const sessionRecord = sessions.find(session => session.id === sessionRef);
    const record = rowSessions[key] ?? sessionRecord;
    const profile = profileOfViewKey(key);
    const runDescriptor = rowRunStatus(row, sessionRecord);
    const runStatus = runDescriptor?.status;
    const isLive = record !== undefined;
    const isLocallyRunning = runningViewKeys.has(key);
    const isRunning = isSessionRunning(isLocallyRunning, runStatus);
    const profileMessageCaller = rowProfileMessageCaller(row, sessionRecord);
    // The model the next run uses: the pane's title strip names its provider and
    // id, and the effort it will run at (the stored pick, else the option's own).
    const modelChoice = record === undefined ? undefined : resolveRunModelChoice(record);
    const assistantPresentation = assistantPresentationByView[key];
    const hasLiveAttachedRun =
      isLive && (runStatus === 'running' || attachedRunViewKeysRef.current.has(key));
    // The active run, only where it is proven: this client's own turn while it runs here (never a poll that
    // may be stale before a local start has an id), else this pane's own running server descriptor. A
    // disagreement proves nothing.
    const serverTurnId = runStatus === 'running' ? runDescriptor?.turn_id : undefined;
    const localTurnId = isLocallyRunning ? runInteractionStatesByView[key]?.turnId : undefined;
    const provenTurnId = isLocallyRunning
      ? localTurnId !== undefined && (serverTurnId === undefined || serverTurnId === localTurnId)
        ? localTurnId
        : undefined
      : serverTurnId;
    const activeTurnId = isLive && isRunning && hasLiveAttachedRun ? provenTurnId : undefined;
    const interactionState = runInteractionStatesByView[key];
    // A retained ended run's message may still mirror the interaction it held; only an own running run asks.
    const pending = interactionState?.received
      ? interactionState.pending
      : runningViewKeys.has(key)
        ? assistantPresentation?.message?.pending
        : undefined;
    const settings = record?.frontCompaction ?? {enabled: true, delete_mode: 'permanent' as const};
    const isFrontCompactionMode =
      frontCompactionModeViewKey === key &&
      settings.enabled &&
      isLive &&
      !isRunning &&
      !isCompactionInProgress &&
      !isModelDefaultUpdating &&
      resettingViewKey === null &&
      frontCompactingViewKey === null;
    const isFrontCompactionConfirmationOpen = frontCompactionTarget?.viewKey === key;
    return {
      viewKey: key,
      label: row?.label ?? sessionRefOfViewKey(key),
      session: record,
      sessionRef: record?.sessionRef,
      profile,
      isLive,
      isRunning,
      profileMessageCaller,
      isCompacting: record?.sessionRef !== undefined && compactingSessionRef === record.sessionRef,
      modelChoice,
      isStreaming: isRunning && pending === undefined,
      pendingDraft: isRunning && pending !== undefined,
      effort: modelChoice?.effort,
      provider: modelChoice?.option?.provider,
      model: modelChoice?.option?.id,
      effortLabel:
        modelChoice === undefined
          ? undefined
          : modelChoice.effort ??
            (modelChoice.option === undefined ? undefined : defaultEffortFor(modelChoice.option)),
      hasLiveAttachedRun,
      activeTurnId,
      assistantPresentation,
      isFrontCompactionSelectionMode: isFrontCompactionMode && !isFrontCompactionConfirmationOpen,
      isFrontCompactionConfirmationOpen,
      frontCompactionSettings: settings,
    };
  };
  /** What a pane's destructive commands need: its own view, session and guards. */
  const actionTargetOf = (
    pane: ReturnType<typeof paneView>,
    session: Session,
  ): PaneActionTarget => ({
    viewKey: pane.viewKey,
    sessionRef: pane.sessionRef,
    profile: pane.profile,
    title: pane.label,
    session,
    isLive: pane.isLive,
    isRunning: pane.isRunning,
  });
  /**
   * The panes on screen. A phone shows one conversation at a time: the focused
   * pane keeps its place in the arrangement, and the others stay mounted but are
   * not painted, so a background run keeps streaming into a transcript that is
   * ready the moment its number is tapped.
   */
  const shownPaneKeys = isMobile && panes.keys.includes(activeViewKey) ? [activeViewKey] : panes.keys;
  // One pane on screen still takes the whole area: the lane width is the
  // composer's, not the transcript's, or the transcript's scrollbar would stop
  // at the lane instead of reaching the window edge (`composerLane` in ViewPane).
  const isSinglePane = shownPaneKeys.length === 1;
  // What the panes would each hold, and how much room the row actually has. The
  // fit rule turns those into the widths they render at: every pane keeps the
  // fold floor, as many as the room allows reach the usable minimum (largest
  // first), and nothing is pushed off the row.
  const [paneGroupRef, paneGroupMeasuredPx] = useElementWidth();
  const [paneOwnWidths, setPaneOwnWidths] = useState<Record<number, number>>({});
  const reportPaneOwnWidth = useCallback((index: number, widthPx: number) => {
    setPaneOwnWidths(current => (current[index] === widthPx ? current : {...current, [index]: widthPx}));
  }, []);
  const paneFittedWidths = shownPaneKeys.length > 1
    ? fitPaneWidths(
        shownPaneKeys.map((_, index) => paneOwnWidths[index] ?? appConfig.conversation_pane_default_size),
        paneGroupMeasuredPx,
        appConfig.conversation_pane_min_size,
        appConfig.conversation_pane_fold_width,
        // The focused pane is the one holding the composer, so the room goes to
        // it first: a folded pane must never be the one you are typing into.
        shownPaneKeys.indexOf(activeViewKey),
      )
    : [];
  // A drag moves one boundary, so its result has to outrank the fit rule until
  // the row changes shape: otherwise the next fit would redistribute the row and
  // the pane left of the divider would move too.
  const [paneDragWidths, setPaneDragWidths] = useState<number[] | null>(null);
  const paneWidths = paneDragWidths ?? paneFittedWidths;
  const paneResizeSettersRef = useRef(new Map<number, (widthPx: number) => void>());
  const paneDragBaseRef = useRef<number[] | null>(null);
  /** The last widths the drag produced, so the release commits what is on screen. */
  const paneDragWidthsRef = useRef<number[] | null>(null);
  const registerPaneResize = useCallback((index: number, resize: (widthPx: number) => void) => {
    paneResizeSettersRef.current.set(index, resize);
  }, []);
  /** A divider drag starts from the widths on screen, not from the stored ones. */
  const startPaneDrag = (index: number): void => {
    paneDragBaseRef.current = paneWidths;
    void index;
  };
  /**
   * Drag one divider: the pane on its left grows by exactly what the panes on its
   * right give up, and every other pane on the row stays where it is.
   *
   * Moves are ignored unless a gesture is actually open. The pointer follow runs
   * on `window`, so a stray move after the release would otherwise keep resizing
   * the row with no button held.
   */
  const dragPaneBoundary = (index: number, delta: number): void => {
    const base = paneDragBaseRef.current;
    if (base === null || base.length < 2) {
      return;
    }
    const moved = movePaneBoundary(
      base,
      index,
      delta,
      appConfig.conversation_pane_min_size,
      appConfig.conversation_pane_fold_width,
    );
    paneDragWidthsRef.current = moved;
    setPaneDragWidths(moved);
  };
  /** Commit the moved widths back to each pane, so they persist and the row agrees. */
  const endPaneDrag = (): void => {
    if (paneDragBaseRef.current === null) {
      return;
    }
    paneDragBaseRef.current = null;
    const committed = paneDragWidthsRef.current;
    paneDragWidthsRef.current = null;
    // A keyboard resize moves the pane's own size and produces no boundary move;
    // committing the fitted widths there would undo the step.
    if (committed === null) {
      return;
    }
    committed.forEach((widthPx, index) => paneResizeSettersRef.current.get(index)?.(widthPx));
  };
  // A different row shape (another pane, another window) is what the fit rule is
  // for; the drag result stops applying.
  useEffect(() => {
    paneDragWidthsRef.current = null;
    paneDragBaseRef.current = null;
    setPaneDragWidths(null);
  }, [panes.keys.length, paneGroupMeasuredPx]);

  if (!activeSession || !activeRowSession) {
    // No session list yet — the first poll has not answered, the server has no
    // sessions, or it refused the request. There is no row to lay the shell out
    // around, so say so rather than paint an empty page, and keep the token
    // prompt reachable: it is the only way a refused tab can recover. This sits
    // below every hook: an early return above one would change the hook order
    // between renders.
    return (
      <VStack align="center" justify="center" gap={2} height="100vh" width="100%">
        <Text type="label" weight="semibold">
          No sessions
        </Text>
        <Text type="supporting" color="secondary">
          The server has not listed a session yet. It appears here as soon as it answers.
        </Text>
        <TokenRequestDialog />
      </VStack>
    );
  }

  return (
    <AppShell
      variant="surface"
      height="fill"
      contentPadding={0}
      sideNav={
        <SessionNavigation
          groups={listGroups}
          workspaces={workspaces}
          listedWorkspaces={workspaceList.workspaces}
          selectedWorkspace={selectedWorkspace}
          onSelectWorkspace={setPickedWorkspace}
          collapsedRefs={collapsedGroups}
          onCollapsedChange={changeGroupCollapsed}
          rowTurns={rowTurns}
          sessions={sessions}
          runningViewKeys={runningViewKeys}
          activeViewKey={readmeInPane ? '' : activeViewKey}
          onSelect={activateView}
          onOpenPane={openViewInPane}
          canOpenPane={canOpenAnotherPane}
          paneLimit={paneLimit}
          onDuplicate={appConfig.duplicate_enabled ? duplicateRow : undefined}
          canDuplicate={canDuplicateRow}
          paneCount={panes.keys.length}
          openLeftPanel={leftPanel}
          onSelectLeftPanel={selectLeftPanel}
          unreadCount={unreadNotificationCount}
          hasUnreadError={hasUnreadError}
          onShowReadme={showReadme}
          isReadmeShown={isReadmeShown}
          colorScheme={colorScheme}
          onToggleColorScheme={onToggleColorScheme}
          paneViews={panes.keys.map(paneViewKey => ({viewKey: paneViewKey, label: paneView(paneViewKey).label}))}
          activePaneIndex={panes.keys.indexOf(activeViewKey)}
          onFocusPane={focusViewPane}
          onOpenProfileEditor={() => {
            setHasOpenedProfileEditor(true);
            setIsProfileEditorOpen(true);
          }}
        />
      }
    >
      <VStack xstyle={styles.shell}>
        <MobileBreakpointReporter onBreakpoint={setIsMobile} />
        {/* The quote action for a selection in the conversation. A hidden layer
            takes no room in the stack, so it sits with the shell's children. */}
        <SelectionMenu
          anchor={quoteTarget?.anchor ?? null}
          onQuote={quoteSelectionIntoComposer}
          onDismiss={dismissQuote}
        />
        <Layout
          height="fill"
          content={
            <LayoutContent
              isScrollable={false}
              padding={0}
              role="region"
              label="Agent conversation"
            >
              {/* The visual header is gone; this keeps the session title as the
                  page's top-level heading for assistive technology. The README
                  brings its own h1. */}
              {!isReadmeShown && (
                <VisuallyHidden as="div">
                  <Heading level={1}>{activeRowSession.title}</Heading>
                </VisuallyHidden>
              )}
              <HStack
                ref={conversationFrameRef}
                align="stretch"
                justify="center"
                gap={0}
                width="100%"
                height="100%"
                xstyle={styles.conversationFrame}
              >
                <HStack
                  ref={paneGroupRef}
                  align="stretch"
                  gap={0}
                  height="100%"
                  width="100%"
                  maxWidth="100%"
                  // When even the folded floor does not fit, the row scrolls
                  // instead of pushing a pane off the screen: every pane stays
                  // reachable, which is the promise the fold makes.
                  style={shownPaneKeys.length > 1 ? {overflowX: 'auto'} : undefined}
                  data-pane-group=""
                >
                  {panes.keys.map((paneViewKey, index) => {
                    const pane = paneView(paneViewKey);
                    const isFocusedPane = paneViewKey === activeViewKey;
                    const paneNode = (
                      <ViewPane
                        viewKey={paneViewKey}
                        label={pane.label}
                        session={pane.session}
                        profile={pane.profile}
                        isLive={pane.isLive}
                        isRunning={pane.isRunning}
                        profileMessageCaller={pane.profileMessageCaller}
                        isStreaming={pane.isStreaming}
                        pendingDraft={pane.pendingDraft}
                        effort={pane.effort}
                        provider={pane.provider}
                        model={pane.model}
                        effortLabel={pane.effortLabel}
                        hasLiveAttachedRun={pane.hasLiveAttachedRun}
                        activeTurnId={pane.activeTurnId}
                        isFocused={isFocusedPane}
                        isReadmeShown={readmeInPane && isFocusedPane}
                        isHidden={!shownPaneKeys.includes(paneViewKey)}
                        isDivided={shownPaneKeys.length > 1 && index > 0}
                        // Every pane shows its tab title strip: the session, its
                        // profile and the provider, model and effort of its next
                        // run, whether one pane or four are on screen.
                        showHeader
                        composerSessionId={sessionRefOfViewKey(paneViewKey)}
                        libraryWorkspace={libraryWorkspace(libraryLayout, pane.session?.rootId)}
                        onSubmitComposer={(value, images, files, options) =>
                          submitMessage(
                            {
                              viewKey: paneViewKey,
                              session: pane.session,
                              profile: pane.profile,
                              title: pane.label,
                              isRunning: pane.isRunning,
                            },
                            value,
                            images,
                            files,
                            options,
                          )}
                        onStopComposer={() =>
                          stopRun({
                            viewKey: paneViewKey,
                            session: pane.session,
                            title: pane.label,
                          })}
                        isComposerDisabled={readmeInPane}
                        placeholder={readmeInPane
                          ? 'Choose a session to start chatting'
                          : 'Ask the agent to inspect a task…'}
                        defaultPanel={index === 0 ? initialPanePanel : null}
                        panelStorageId={`${appConfig.conversation_pane_panel_storage_prefix}-${index}`}
                        // One conversation puts its panel on the window's right
                        // edge, the way the single-pane app anchors it.
                        isPanelAtWindowEdge={
                          shownPaneKeys.length === 1 &&
                          appConfig.conversation_pane_panel_window_edge
                        }
                        onUsePrompt={asset => usePrompt(paneViewKey, asset)}
                        onUseTemplate={asset => useTemplate(paneViewKey, asset)}
                        onUseSkill={asset => useSkill(paneViewKey, asset)}
                        onRegisterComposerInsert={registerComposerInsert}
                        slashCommands={pane.isLive && pane.session?.sessionRef !== undefined
                          ? builtInSlashCommands(appConfig.plan_mode_enabled)
                          : undefined}
                        onSlashCommand={name => runSlashCommand(paneViewKey, name)}
                        onSlashError={message => reportSlashError(paneViewKey, message)}
                        composerChrome={paneComposerChrome(pane)}
                        // One pane on screen: the composer carries the lane width,
                        // with its dividers, so the transcript keeps the window.
                        composerLane={isSinglePane && !isMobile && index === 0
                          ? {widthPx: conversation.size, resize: conversation.props}
                          : undefined}
                        composerToolbar={composerToolbar(pane)}
                        composerHeaderActions={composerHeaderActions(pane)}
                        composerFooter={composerFooter}
                        onComposerError={reportComposerError}
                        threads={threads}
                        pendingInputs={pendingInputPresentation}
                        historyBlocks={historyBlocks}
                        failures={sessionFailures[paneViewKey]}
                        assistantPresentation={pane.assistantPresentation}
                        reconnect={runReconnectsByView[paneViewKey]}
                        retry={runRetriesByView[paneViewKey]}
                        waitControls={waitControlsByView[paneViewKey]}
                        onOpenWaitBox={(callId, selectedMessages, release) =>
                          openWaitBox(paneViewKey, callId, selectedMessages, release)}
                        waitPanel={waitPanelViewFor(pane)}
                        onCloseWaitPanel={() => closeWaitBox(paneViewKey)}
                        page={sessionPages[paneViewKey]}
                        isFrontCompactionSelectionMode={pane.isFrontCompactionSelectionMode}
                        isFrontCompactionConfirmationOpen={pane.isFrontCompactionConfirmationOpen}
                        frontCompactionTargetMessageId={
                          frontCompactionTarget?.viewKey === paneViewKey
                            ? frontCompactionTarget.message.id
                            : undefined
                        }
                        onSelectFrontCompaction={
                          pane.isFrontCompactionSelectionMode
                            ? openFrontCompactionConfirmation
                            : undefined
                        }
                        onLoadFull={loadFullMessage}
                        onForkMessage={(() => {
                          if (!appConfig.fork_messages_enabled || !pane.isLive || pane.isRunning || pane.session === undefined || pane.sessionRef === undefined) return undefined;
                          const effectiveProfile = pane.profile ?? pane.session.activeProfile ?? pane.session.defaultProfile;
                          // Only a catalog profile can be forked; an unknown one still
                          // offers the button, which explains what is missing.
                          if (effectiveProfile !== undefined && !isForkableProfile(effectiveProfile)) return undefined;
                          forkTargetsRef.current.set(paneViewKey, {
                            sessionRef: pane.sessionRef,
                            profile: pane.profile,
                            effectiveProfile,
                            title: pane.label,
                            ...(pane.session.profileNames === undefined ? {} : {profileNames: pane.session.profileNames}),
                          });
                          return forkHandlerFor(paneViewKey);
                        })()}
                        onLoadOlderTurns={() => loadOlderMessages(pane.session, paneViewKey)}
                        onFocus={() => focusViewPane(paneViewKey)}
                        onClose={panes.keys.length > 1 ? () => closeViewPane(paneViewKey) : undefined}
                      />
                    );
                    // A pane that is not on screen (a phone) keeps its place in
                    // the arrangement without taking room from the visible one.
                    if (!shownPaneKeys.includes(paneViewKey) || shownPaneKeys.length === 1) {
                      return <Fragment key={paneViewKey}>{paneNode}</Fragment>;
                    }
                    return (
                      <PaneColumn
                        key={paneViewKey}
                        storageId={`${appConfig.conversation_pane_resize_storage_prefix}-${index}`}
                        defaultSizePx={appConfig.conversation_pane_default_size}
                        minSizePx={appConfig.conversation_pane_min_size}
                        maxSizePx={appConfig.conversation_pane_max_size}
                        foldWidthPx={appConfig.conversation_pane_fold_width}
                        widthPx={paneWidths[index]}
                        onSizeChange={widthPx => reportPaneOwnWidth(index, widthPx)}
                        onRegisterResize={resize => registerPaneResize(index, resize)}
                        onResizeStart={() => startPaneDrag(index)}
                        onResizeDelta={delta => dragPaneBoundary(index, delta)}
                        onResizeEnd={endPaneDrag}
                        isFlexible={index === panes.keys.length - 1}
                        handleLabel={`Resize pane ${index + 1}`}
                        folded={
                          <FoldedPane
                            number={index + 1}
                            label={pane.label}
                            isRunning={pane.isRunning}
                          />
                        }
                      >
                        {paneNode}
                      </PaneColumn>
                    );
                  })}
                </HStack>
              </HStack>
            </LayoutContent>
          }
        />
        {leftPanel === 'search' && (
          <ProfileSearchPanel
            region={leftPanelRegion}
            groups={listGroups}
            sessions={sessions}
            rowTurns={rowTurns}
            runningViewKeys={runningViewKeys}
            activeViewKey={readmeInPane ? '' : activeViewKey}
            onSelectView={nextViewKey => {
              activateView(nextViewKey);
              closeLeftPanel();
            }}
            onClose={closeLeftPanel}
          />
        )}
        {leftPanel === 'settings' && (
          <RunSettingsPanel
            region={leftPanelRegion}
            onClose={closeLeftPanel}
            sessionTitle={activeRowSession.title}
            sessionTurns={activeRowSession.turns}
          />
        )}
        {leftPanel === 'notifications' && (
          <NotificationPanel
            notifications={notifications}
            region={leftPanelRegion}
            onClose={closeLeftPanel}
            onClear={() => setNotifications([])}
            onSelectSession={sessionId => {
              selectSession(sessionId);
              closeLeftPanel();
            }}
          />
        )}
        {leftPanel === 'checkpoints' && (
          <CheckpointPanel
            sessionId={activeSessionId}
            profile={activeProfile}
            isRunning={isRunning}
            region={leftPanelRegion}
            restorePollMs={appConfig.checkpoint_restore_poll_ms}
            pathsPreviewLimit={appConfig.checkpoint_paths_preview_limit}
            pathsMaxHeightPx={appConfig.checkpoint_paths_max_height_px}
            onClose={closeLeftPanel}
          />
        )}
        {leftPanel === 'panes' && (
          <PanesPanel
            rows={panes.keys.map((paneViewKey, index) => {
              const pane = paneView(paneViewKey);
              return {
                viewKey: paneViewKey,
                number: index + 1,
                title: paneTitleText({
                  sessionTitle: pane.session?.title ?? pane.label,
                  profile: pane.profile,
                  provider: pane.provider,
                  model: pane.model,
                  effort: pane.effortLabel,
                }),
                isRunning: pane.isRunning,
                isFocused: paneViewKey === activeViewKey,
              };
            })}
            limit={paneLimit}
            region={leftPanelRegion}
            onFocusPane={viewKey => {
              focusViewPane(viewKey);
              revealPaneView(viewKey);
              closeLeftPanel();
            }}
            onClose={closeLeftPanel}
          />
        )}
      </VStack>
      {hasOpenedProfileEditor && (
        <LazyLoadBoundary name="the profile editor">
          <Suspense fallback={null}>
            <CatalogEditorDialog
              isOpen={isProfileEditorOpen}
              onClose={() => setIsProfileEditorOpen(false)}
              onChanged={() => refreshSessionsRef.current?.()}
              workspaces={workspaces}
              isWorkspaceLayout={workspaceLayout}
              isWorkspaceReady={workspaceList.isReady}
              workspaceError={workspaceList.error}
              onRetryWorkspaces={() => loadWorkspaces()}
              selectedWorkspace={selectedWorkspace}
              onSelectWorkspace={setPickedWorkspace}
            />
          </Suspense>
        </LazyLoadBoundary>
      )}
      <ForkDialog
        request={pendingFork?.request ?? null}
        isBusy={forkBusy}
        onCancel={() => {
          if (!forkBusy) setPendingFork(null);
        }}
        onSubmit={answer => void submitFork(answer)}
      />
      <TokenRequestDialog />
    </AppShell>
  );
}

export default App;
