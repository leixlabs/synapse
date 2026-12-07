/**
 * Synapse Background Service Worker
 * Handles auto-collection and message routing
 */

import { logger } from '../lib/logger.js';
import {
  upsertBatchToLocalServer,
  truncateText,
} from '../lib/local-server-client.js';
import { validateConfig, getConfig, updateLastCollectTime } from '../lib/storage.js';

// Global lock to prevent concurrent processing of batches
let isProcessing = false;
const processingQueue: Array<() => Promise<void>> = [];

async function acquireLock(): Promise<void> {
  if (!isProcessing) {
    isProcessing = true;
    return;
  }
  return new Promise((resolve) => {
    processingQueue.push(async () => {
      isProcessing = true;
      resolve();
    });
  });
}

function releaseLock(): void {
  isProcessing = false;
  if (processingQueue.length > 0) {
    const next = processingQueue.shift();
    if (next) next();
  }
}

/**
 * Build the one-line summary shown in the popup's Recent list.
 * Example: "Collected 10 items (2 new, 3 updated, 5 unchanged) · 1 failed"
 *
 * `unchanged` means the post was already stored byte-for-byte; only its metrics
 * may have moved. It is reported apart from `updated` so the list reflects real
 * content changes instead of every post the sweep happened to see.
 * Sections that are zero are omitted so the common case stays short.
 * The source is not repeated here — the popup renders it as its own badge.
 */
function buildCollectSummary(
  total: number,
  saved: number,
  updated: number,
  unchanged: number,
  errors: number,
  skipped: number,
): string {
  const parts: string[] = [];
  if (saved > 0) parts.push(`${saved} new`);
  if (updated > 0) parts.push(`${updated} updated`);
  if (unchanged > 0) parts.push(`${unchanged} unchanged`);
  if (errors > 0) parts.push(`${errors} failed`);
  if (parts.length === 0) parts.push('nothing saved');

  let summary = `Collected ${total} items (${parts.join(', ')})`;
  if (skipped > 0) summary += ` · ${skipped} skipped`;
  return summary;
}

/** Per-item outcome kept in the log entry so the console shows what changed. */
interface CollectItemLog {
  status: string;
  id?: string;
  url?: string;
  title?: string;
  error?: string;
}

function buildItemLogs(
  contents: CollectedContent[],
  results: any[] | undefined,
): CollectItemLog[] {
  return contents.map((content, index) => {
    const result = Array.isArray(results) ? results[index] : undefined;
    return {
      status: result?.status ?? 'unknown',
      id: result?.id,
      url: content.url,
      title: truncateText(content.text, 40),
      ...(result?.error ? { error: result.error } : {}),
    };
  });
}

/**
 * Handle batch collection request from content script.
 * Uses upsert so the server handles create-vs-update; no client-side duplicate check needed.
 */
async function handleCollectBatch(
  contents: CollectedContent[],
  _pageUID: string,
  surfaceKey?: string,
): Promise<any> {
  await acquireLock();
  try {
    const config = await getConfig();
    const firstSource = contents[0]?.source || 'Unknown';

    const validContents = contents.filter(
      (c) => c.text && c.text.trim().length > 0,
    );
    // `total` counts everything the page yielded, so the log reads
    // "Collected 10 items (2 new, 8 updated) · 2 skipped".
    const total = contents.length;
    const skipped = total - validContents.length;

    if (validContents.length === 0) {
      await logger.warn(`No collectable items found on page (${firstSource})`, {
        summary: `Collected 0 items · ${skipped} skipped`,
        data: { source: firstSource, pageUID: _pageUID, total, skipped },
      });
      return { success: true, collected: 0, saved: 0, updated: 0, unchanged: 0, errors: 0, skipped, total };
    }

    if (config.debugMode) {
      for (const content of validContents) {
        await logger.info('🛠 DEBUG: Parsed content (NOT saved)', {
          summary: truncateText(content.text),
          data: content,
        });
        console.log('[Synapse DEBUG] Parsed content JSON:', JSON.stringify(content, null, 2));
      }
      await logger.info(`Parsed ${total} items from ${firstSource} (debug mode, nothing saved)`, {
        summary: `Parsed ${total} items (debug mode, not saved)`,
        data: { source: firstSource, pageUID: _pageUID, total, skipped },
      });
      return { success: true, collected: 0, saved: 0, updated: 0, unchanged: 0, errors: 0, skipped, total };
    }

    const configStatus = await validateConfig();
    if (!configStatus.valid) {
      const error = `Missing configuration: ${configStatus.missing.join(', ')}`;
      await logger.error(error);
      throw new Error(error);
    }

    const result = await upsertBatchToLocalServer(validContents);
    const saved: number = result?.saved ?? 0;
    const updated: number = result?.updated ?? 0;
    // Posts already stored with identical content. The server only counts a
    // real content change as an update, so this is the "seen again" bucket.
    const unchanged: number = result?.unchanged ?? 0;
    const errors: number = result?.errors ?? 0;
    const collected = saved + updated;

    if (validContents[0]) {
      // A surface key (e.g. "x:replies") keeps per-tab intervals independent;
      // without one, fall back to the plain source name.
      await updateLastCollectTime(surfaceKey || validContents[0].source);
    }

    const summary = buildCollectSummary(total, saved, updated, unchanged, errors, skipped);
    const details = {
      source: firstSource,
      pageUID: _pageUID,
      total,
      saved,
      updated,
      unchanged,
      errors,
      skipped,
      items: buildItemLogs(validContents, result?.results),
    };

    if (errors > 0 && collected === 0 && unchanged === 0) {
      await logger.error(`Batch failed: ${errors}/${total} items rejected by server`, {
        summary,
        data: details,
      });
    } else if (collected > 0) {
      await logger.success(
        `Batch complete: ${saved} saved, ${updated} updated, ${unchanged} unchanged, ${errors} errors, ${skipped} skipped`,
        { summary, data: details },
      );
    } else if (unchanged > 0) {
      // Nothing changed on this sweep. That is a successful collection, not a
      // warning, and the summary already spells out "N unchanged" so it cannot
      // be mistaken for content churn.
      await logger.success(`Batch complete: no content changes (${unchanged} unchanged)`, {
        summary,
        data: details,
      });
    } else {
      await logger.warn(`Batch produced no saved items (${errors} errors)`, {
        summary,
        data: details,
      });
    }

    return { success: true, collected, saved, updated, unchanged, errors, skipped, total };
  } finally {
    releaseLock();
  }
}

// Listen for messages from content scripts and popup
chrome.runtime.onMessage.addListener((message, sender, sendResponse) => {
  (async () => {
    try {
      switch (message.type) {
        case 'CONTENT_SCRIPT_READY':
          console.log(`[Synapse] Content script ready: ${message.source}`);
          sendResponse({ success: true });
          break;

        case 'CONTENT_TO_BG_PROCESS':
          const batchResult = await handleCollectBatch(
            message.contents,
            message.pageUID,
            message.surface,
          );
          sendResponse(batchResult);
          break;

        case 'VALIDATE_CONFIG':
          const configStatus = await validateConfig();
          sendResponse(configStatus);
          break;

        case 'GET_CONFIG':
          const config = await getConfig();
          sendResponse({ success: true, config });
          break;

        default:
          sendResponse({ success: false, error: 'Unknown message type' });
      }
    } catch (err: any) {
      await logger.error('Error processing message', {
        data: { type: message.type, error: err.message },
      });
      sendResponse({ success: false, error: err.message });
    }
  })();

  return true;
});

// Handle extension install/update
chrome.runtime.onInstalled.addListener(async (details) => {
  if (details.reason === 'install') {
    await logger.info('Synapse extension installed');
    chrome.runtime.openOptionsPage();
  } else if (details.reason === details.reason) {
    // Workaround for update check
    await logger.info('Synapse extension updated', {
      data: { previousVersion: (details as any).previousVersion },
    });
  }
});

console.log('[Synapse] Service worker started');
