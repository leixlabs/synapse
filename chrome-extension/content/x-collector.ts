/**
 * X.com Content Collector
 * Extracts feed content from X.com (Twitter)
 */
(() => {
  /**
   * Extract text content from a tweet element
   */
  function extractTweetText(tweetElement: Element): string {
    // Long posts render truncated in the DOM with a "Show more" button; the
    // payload holds the complete body, so prefer it whenever it is present.
    const fullText = readNoteTweetText(tweetElement);
    if (fullText) return fullText;

    const textElement = tweetElement.querySelector('[data-testid="tweetText"]');
    if (!textElement) return '';
    return (textElement as HTMLElement).innerText || '';
  }

  /**
   * Extract hashtags from tweet text
   * Matches hashtags in format: #word or #中文 (supports non-Latin characters)
   */
  function extractHashtags(text: string): string[] {
    if (!text) return [];
    // Match hashtags: # followed by word characters (including Unicode letters)
    const hashtagRegex = /#([\w\u4e00-\u9fa5]+)/g;
    const matches = text.matchAll(hashtagRegex);
    const tags = new Set<string>();
    for (const match of matches) {
      tags.add(match[1]); // Add the hashtag without the # symbol
    }
    return Array.from(tags);
  }

  /**
   * Convert image URL to Base64 string
   */
  async function imageUrlToBase64(url: string): Promise<string> {
    try {
      const response = await fetch(url);
      const blob = await response.blob();
      return await new Promise((resolve, reject) => {
        const reader = new FileReader();
        reader.onloadend = () => resolve(reader.result as string);
        reader.onerror = reject;
        reader.readAsDataURL(blob);
      });
    } catch (err) {
      console.error('[Synapse] Failed to convert image to base64:', url, err);
      return url; // Fallback to original URL
    }
  }

  /**
   * Extract images and videos from a tweet element
   */
  async function extractTweetMedia(
    tweetElement: Element,
  ): Promise<{ images: string[]; videos: string[] }> {
    const images: string[] = [];
    const videos: string[] = [];

    // Find video containers first to prioritize motion content
    const videoContainers = tweetElement.querySelectorAll('[data-testid="videoPlayer"]');
    const videoPosters = new Set<string>();

    videoContainers.forEach((container) => {
      const video = container.querySelector('video');
      if (video) {
        const src = video.src;
        const poster = video.getAttribute('poster');

        if (src && !videos.includes(src)) {
          videos.push(src);
        } else if (!src) {
          const source = video.querySelector('source');
          if (source && source.src && !videos.includes(source.src)) {
            videos.push(source.src);
          }
        }

        if (poster) {
          videoPosters.add(poster);
        }
      }
    });

    // Find all images in the tweet (excluding profile pics and emojis)
    const photoContainers = tweetElement.querySelectorAll('[data-testid="tweetPhoto"]');
    photoContainers.forEach((container) => {
      const imgElements = container.querySelectorAll('img');
      imgElements.forEach((img) => {
        let src = img.src;

        // Skip if this image is a video poster to avoid duplicates
        if (videoPosters.has(src)) {
          return;
        }

        // Get higher quality version of the image
        if (src.includes('pbs.twimg.com')) {
          src = src.replace(/&name=\w+/, '&name=large');
        }

        if (!images.includes(src)) {
          images.push(src);
        }
      });
    });

    // Convert images to base64
    const base64Images = await Promise.all(images.map((url) => imageUrlToBase64(url)));

    return { images: base64Images, videos };
  }

  /**
   * Parse X.com time string to ISO format
   */
  function parseXTime(timeText: string): string {
    const now = new Date();
    timeText = timeText.trim();

    // Handle relative: "5h", "2m", "10s"
    const relativeMatch = timeText.match(/^(\d+)([hms])$/);
    if (relativeMatch) {
      const value = parseInt(relativeMatch[1]);
      const unit = relativeMatch[2];
      const date = new Date(now);
      if (unit === 'h') date.setHours(date.getHours() - value);
      if (unit === 'm') date.setMinutes(date.getMinutes() - value);
      if (unit === 's') date.setSeconds(date.getSeconds() - value);
      return date.toISOString();
    }

    // Handle "Jan 6"
    const monthDayMatch = timeText.match(/^([A-Z][a-z]{2})\s+(\d{1,2})$/);
    if (monthDayMatch) {
      const months: Record<string, number> = {
        Jan: 0,
        Feb: 1,
        Mar: 2,
        Apr: 3,
        May: 4,
        Jun: 5,
        Jul: 6,
        Aug: 7,
        Sep: 8,
        Oct: 9,
        Nov: 10,
        Dec: 11,
      };
      const month = months[monthDayMatch[1]];
      const day = parseInt(monthDayMatch[2]);
      const date = new Date(now.getFullYear(), month, day);
      // If date is in future, assume last year
      if (date > now) date.setFullYear(date.getFullYear() - 1);
      return date.toISOString();
    }

    // Handle "Jan 6, 2024"
    const fullDateMatch = timeText.match(/^([A-Z][a-z]{2})\s+(\d{1,2}),\s+(\d{4})$/);
    if (fullDateMatch) {
      const months: Record<string, number> = {
        Jan: 0,
        Feb: 1,
        Mar: 2,
        Apr: 3,
        May: 4,
        Jun: 5,
        Jul: 6,
        Aug: 7,
        Sep: 8,
        Oct: 9,
        Nov: 10,
        Dec: 11,
      };
      const month = months[fullDateMatch[1]];
      const day = parseInt(fullDateMatch[2]);
      const year = parseInt(fullDateMatch[3]);
      return new Date(year, month, day).toISOString();
    }

    // Fallback to native parsing
    const parsed = new Date(timeText);
    return !isNaN(parsed.getTime()) ? parsed.toISOString() : now.toISOString();
  }

  /**
   * Extract timestamp from a tweet element
   */
  function extractTweetTimestamp(tweetElement: Element): string {
    const timeElement = tweetElement.querySelector('time');
    if (timeElement) {
      // Priority 1: ISO datetime attribute
      const isoString = timeElement.getAttribute('datetime');
      if (isoString) return isoString;

      // Priority 2: Visual text parsing
      const visualText = timeElement.textContent || '';
      if (visualText) return parseXTime(visualText);
    }
    return new Date().toISOString();
  }

  /**
   * Extract tweet URL from a tweet element.
   * The time link is the permalink. Photo, video, and analytics links are not.
   */
  function extractTweetUrl(tweetElement: Element): string {
    const timeElement = tweetElement.querySelector('time');
    if (timeElement) {
      const linkElement = timeElement.closest('a');
      if (linkElement) {
        return linkElement.href;
      }
    }
    return window.location.href;
  }

  interface XThreadFields {
    statusId: string;
    conversationId?: string;
    inReplyToStatusId?: string;
    inReplyToUsername?: string;
    threadPosition?: number;
  }

  function statusIdFromHref(href: string): string {
    if (!href) return '';
    try {
      const url = new URL(href, window.location.href);
      const match = url.pathname.match(/\/status(?:es)?\/(\d+)/i);
      return match ? match[1] : '';
    } catch {
      const match = href.match(/\/status(?:es)?\/(\d+)/i);
      return match ? match[1] : '';
    }
  }

  function cleanHandle(value: string): string {
    const handle = (value || '').trim().replace(/^@/, '');
    if (!handle || /[\s/"\\]/.test(handle) || handle.length > 15) return '';
    return handle;
  }

  function canonicalXStatusUrl(username: string, statusId: string, fallbackHref: string): string {
    if (!statusId) return fallbackHref;
    const fromUrl = statusIdFromHref(fallbackHref) === statusId ? handleFromHref(fallbackHref) : '';
    const handle = cleanHandle(username) || fromUrl;
    if (!handle) return `https://x.com/i/status/${statusId}`;
    return `https://x.com/${handle}/status/${statusId}`;
  }

  function handleFromHref(href: string): string {
    try {
      const parts = new URL(href, window.location.href).pathname.split('/').filter(Boolean);
      const statusAt = parts.findIndex(
        (part) => part.toLowerCase() === 'status' || part.toLowerCase() === 'statuses',
      );
      if (statusAt <= 0) return '';
      const handle = parts[statusAt - 1];
      if (/^(i|web|intent)$/i.test(handle)) return '';
      return cleanHandle(handle);
    } catch {
      return '';
    }
  }

  /**
   * A thread affordance (Show this thread / Show more replies), not the timestamp,
   * photo, or analytics link. The href's status id is the conversation anchor.
   */
  function threadAnchorStatusId(anchor: Element): string {
    if (anchor.querySelector('time')) return '';
    if (anchor.querySelector('[data-testid="tweetText"]')) return '';
    if (anchor.closest('[data-testid="quoteTweet"]')) return '';
    const href = anchor.getAttribute('href') || '';
    if (/\/(analytics|photo|video)(\/|$)/i.test(href)) return '';
    return statusIdFromHref(href);
  }

  /**
   * Full text of a long post.
   *
   * X truncates long posts in the DOM: `[data-testid="tweetText"]` only holds
   * the first paragraph or so and a "Show more" button follows. The complete
   * body lives in the tweet payload under `note_tweet.text`, so read that
   * instead of clicking through. Returns '' for ordinary short posts, where
   * the DOM already has everything.
   */
  function readNoteTweetText(tweetElement: Element): string {
    const host = tweetElement as unknown as Record<string, unknown>;
    let fiberKey = '';
    for (const key of Object.keys(host)) {
      if (key.startsWith('__reactFiber') || key.startsWith('__reactInternalInstance')) {
        fiberKey = key;
        break;
      }
    }
    if (!fiberKey) return '';

    let fiber = host[fiberKey] as { memoizedProps?: any; pendingProps?: any; return?: any } | null;
    for (let depth = 0; depth < 40 && fiber; depth++) {
      const props = fiber.memoizedProps || fiber.pendingProps;
      const tweet = props?.tweet || props?.tweetResult?.result || props?.status;
      if (tweet) {
        const noteText = tweet.note_tweet?.text;
        if (typeof noteText === 'string' && noteText.trim()) {
          return noteText;
        }
        return '';
      }
      fiber = fiber.return || null;
    }
    return '';
  }

  function readTweetRecord(tweetElement: Element): {
    statusId: string;
    conversationId: string;
    inReplyToStatusId: string;
    inReplyToUsername: string;
  } | null {
    const host = tweetElement as unknown as Record<string, unknown>;
    let fiberKey = '';
    for (const key of Object.keys(host)) {
      if (key.startsWith('__reactFiber') || key.startsWith('__reactInternalInstance')) {
        fiberKey = key;
        break;
      }
    }
    if (!fiberKey) return null;

    let fiber = host[fiberKey] as { memoizedProps?: any; pendingProps?: any; return?: any } | null;
    for (let depth = 0; depth < 40 && fiber; depth++) {
      const props = fiber.memoizedProps || fiber.pendingProps;
      const tweet = props?.tweet || props?.tweetResult?.result || props?.status;
      if (tweet) {
        const legacy = tweet.legacy || tweet;
        const statusId = String(tweet.rest_id || tweet.id_str || legacy.id_str || '');
        const conversationId = String(
          legacy.conversation_id_str || tweet.conversation_id_str || '',
        );
        const inReplyToStatusId = String(
          legacy.in_reply_to_status_id_str || tweet.in_reply_to_status_id_str || '',
        );
        const inReplyToUsername = String(
          legacy.in_reply_to_screen_name || tweet.in_reply_to_screen_name || '',
        );
        if (statusId || conversationId || inReplyToStatusId) {
          return {
            statusId: /^\d+$/.test(statusId) ? statusId : '',
            conversationId: /^\d+$/.test(conversationId) ? conversationId : '',
            inReplyToStatusId: /^\d+$/.test(inReplyToStatusId) ? inReplyToStatusId : '',
            inReplyToUsername: cleanHandle(inReplyToUsername),
          };
        }
      }
      fiber = fiber.return || null;
    }
    return null;
  }

  function extractReplyUsername(tweetElement: Element): string {
    const links = tweetElement.querySelectorAll('a[href]');
    for (const link of Array.from(links)) {
      if (link.closest('[data-testid="User-Name"]')) continue;
      if (link.closest('[data-testid="Tweet-User-Avatar"]')) continue;
      if (link.closest('[data-testid="tweetText"]')) continue;
      if (link.closest('[data-testid="quoteTweet"]')) continue;
      const quoteCard = link.closest('[role="link"]');
      if (quoteCard && quoteCard !== link && quoteCard.querySelector('[data-testid="tweetText"]')) {
        continue;
      }
      const href = link.getAttribute('href') || '';
      const match = href.match(/^\/([A-Za-z0-9_]{1,15})\/?$/);
      if (!match) continue;
      const label = (link.textContent || '').trim();
      if (!label.startsWith('@')) continue;
      const parentText = (link.parentElement?.textContent || '').replace(/\s+/g, ' ').trim();
      if (parentText.length > 80) continue;
      return match[1];
    }
    return '';
  }

  function precedingConnectorStatus(tweetElement: Element): string {
    const cell = tweetElement.closest('[data-testid="cellInnerDiv"]') || tweetElement;
    let prev = cell.previousElementSibling;
    while (prev) {
      if (prev.querySelector('article[data-testid="tweet"]')) break;
      const link = prev.querySelector('a[href*="/status/"]');
      if (link) {
        const id = threadAnchorStatusId(link);
        if (id) return id;
      }
      prev = prev.previousElementSibling;
    }
    return '';
  }

  function inArticleThreadStatus(tweetElement: Element): string {
    const links = tweetElement.querySelectorAll('a[href*="/status/"]');
    for (const link of Array.from(links)) {
      const id = threadAnchorStatusId(link);
      if (id) return id;
    }
    return '';
  }

  /**
   * Direct parent: the previous tweet, and only when this tweet says it is
   * replying to that tweet's author. A "show more replies" gap is not a parent.
   */
  function directPreviousStatus(tweetElement: Element, replyUsername: string): string {
    if (!replyUsername) return '';
    const cell = tweetElement.closest('[data-testid="cellInnerDiv"]') || tweetElement;
    let prev = cell.previousElementSibling;
    while (prev) {
      const link = prev.querySelector('a[href*="/status/"]');
      if (
        link &&
        !prev.querySelector('article[data-testid="tweet"]') &&
        threadAnchorStatusId(link)
      ) {
        return '';
      }
      const article = prev.querySelector('article[data-testid="tweet"]');
      if (article) {
        const author = extractAuthorInfoX(article).username.toLowerCase();
        if (author && author === replyUsername.toLowerCase()) {
          return statusIdFromHref(extractTweetUrl(article));
        }
        return '';
      }
      prev = prev.previousElementSibling;
    }
    return '';
  }

  function extractXThread(tweetElement: Element): XThreadFields {
    const permalink = extractTweetUrl(tweetElement);
    const fields: XThreadFields = {
      statusId: statusIdFromHref(permalink),
    };
    const replyUser = extractReplyUsername(tweetElement);
    if (replyUser) fields.inReplyToUsername = replyUser;

    const connector = precedingConnectorStatus(tweetElement);
    if (connector && connector !== fields.statusId) {
      fields.conversationId = connector;
    }

    const directParent = directPreviousStatus(tweetElement, replyUser);
    if (directParent && directParent !== fields.statusId) {
      fields.inReplyToStatusId = directParent;
      if (!fields.conversationId) fields.conversationId = directParent;
    }

    const showThread = inArticleThreadStatus(tweetElement);
    if (showThread) {
      fields.conversationId = showThread;
      if (showThread === fields.statusId) fields.threadPosition = 0;
    }

    const record = readTweetRecord(tweetElement);
    if (record) {
      if (!fields.statusId && record.statusId) fields.statusId = record.statusId;
      if (record.conversationId) fields.conversationId = record.conversationId;
      if (record.inReplyToStatusId) fields.inReplyToStatusId = record.inReplyToStatusId;
      if (record.inReplyToUsername) fields.inReplyToUsername = record.inReplyToUsername;
    }

    if (
      !fields.conversationId &&
      fields.statusId &&
      !fields.inReplyToStatusId &&
      !fields.inReplyToUsername
    ) {
      fields.conversationId = fields.statusId;
      if (fields.threadPosition === undefined) fields.threadPosition = 0;
    }

    return fields;
  }

  function applyThreadFields(item: CollectedContent, fields: XThreadFields): void {
    if (fields.statusId) item.statusId = fields.statusId;
    if (fields.conversationId) item.conversationId = fields.conversationId;
    if (fields.inReplyToStatusId) item.inReplyToStatusId = fields.inReplyToStatusId;
    if (fields.inReplyToUsername) item.inReplyToUsername = fields.inReplyToUsername;
    if (fields.threadPosition !== undefined) item.threadPosition = fields.threadPosition;
    if (item.statusId) {
      item.url = canonicalXStatusUrl(item.author?.username || '', item.statusId, item.url);
    }
  }

  /**
   * Fill conversation ids for originals, then number a thread only when every
   * reply's parent is also in the batch (no hidden "show more" gap).
   */
  function finalizeXPosts(items: CollectedContent[]): CollectedContent[] {
    const deduped = dedupeXPosts(items);

    for (const item of deduped) {
      if (!item.statusId) continue;
      const isReply = !!(item.inReplyToStatusId || item.inReplyToUsername);
      if (!item.conversationId && !isReply) {
        item.conversationId = item.statusId;
      }
      if (!isReply && item.threadPosition === undefined && item.conversationId === item.statusId) {
        item.threadPosition = 0;
      }
    }

    const groups = new Map<string, CollectedContent[]>();
    for (const item of deduped) {
      if (!item.conversationId) continue;
      const group = groups.get(item.conversationId) || [];
      group.push(item);
      groups.set(item.conversationId, group);
    }

    for (const group of groups.values()) {
      if (group.length < 2) continue;
      const ordered = [...group].sort((a, b) => {
        const byTime = (a.timestamp || '').localeCompare(b.timestamp || '');
        if (byTime !== 0) return byTime;
        return (a.statusId || '').localeCompare(b.statusId || '');
      });
      let gap = false;
      const seen = new Set<string>();
      for (const item of ordered) {
        if (item.statusId && item.statusId === item.conversationId && !item.inReplyToStatusId) {
          seen.add(item.statusId);
          continue;
        }
        if (!item.inReplyToStatusId || !seen.has(item.inReplyToStatusId)) {
          gap = true;
          break;
        }
        if (item.statusId) seen.add(item.statusId);
      }
      if (gap) continue;
      ordered.forEach((item, index) => {
        item.threadPosition = index;
      });
    }

    return deduped;
  }

  function dedupeXPosts(items: CollectedContent[]): CollectedContent[] {
    const seen = new Map<string, CollectedContent>();
    const deduped: CollectedContent[] = [];
    for (const item of items) {
      const key = item.statusId || item.url;
      if (!key) {
        deduped.push(item);
        continue;
      }
      const prev = seen.get(key);
      if (!prev) {
        seen.set(key, item);
        deduped.push(item);
        continue;
      }
      if (!prev.conversationId && item.conversationId) prev.conversationId = item.conversationId;
      if (!prev.inReplyToStatusId && item.inReplyToStatusId)
        prev.inReplyToStatusId = item.inReplyToStatusId;
      if (!prev.inReplyToUsername && item.inReplyToUsername)
        prev.inReplyToUsername = item.inReplyToUsername;
      if (prev.threadPosition === undefined && item.threadPosition !== undefined) {
        prev.threadPosition = item.threadPosition;
      }
      if ((item.text || '').length > (prev.text || '').length) prev.text = item.text;
    }
    return deduped;
  }

  async function collectPageTweetsX(): Promise<CollectedContent[]> {
    const tweets = findAllTweetsX();
    const resolved = await Promise.all(tweets.map((tweet) => collectTweetDataX(tweet)));
    const withText = resolved.filter((item) => item.text && item.text.trim().length > 0);
    return finalizeXPosts(withText);
  }

  /**
   * Extract author info from a tweet element
   */
  function extractAuthorInfoX(tweetElement: Element): AuthorInfo {
    const userNameLink = tweetElement.querySelector('[data-testid="User-Name"] a');
    let username = '';
    let displayName = '';

    if (userNameLink) {
      const href = userNameLink.getAttribute('href');
      username = href ? href.replace('/', '') : '';
    }

    const displayNameElement = tweetElement.querySelector('[data-testid="User-Name"] span');
    if (displayNameElement) {
      displayName = (displayNameElement as HTMLElement).innerText || '';
    }

    return { username, displayName };
  }

  /**
   * Extract all data from a tweet element
   */
  async function collectTweetDataX(tweetElement: Element): Promise<CollectedContent> {
    const text = extractTweetText(tweetElement);
    const { images, videos } = await extractTweetMedia(tweetElement);
    const timestamp = extractTweetTimestamp(tweetElement);
    const url = extractTweetUrl(tweetElement);
    const author = extractAuthorInfoX(tweetElement);
    const tags = extractHashtags(text);
    const thread = extractXThread(tweetElement);

    const item: CollectedContent = {
      source: 'X' as const,
      type: videos.length > 0 ? 'video' : images.length > 0 ? 'image' : 'text',
      text,
      images,
      videos,
      links: [],
      tags,
      timestamp,
      url,
      author,
      collectedAt: new Date().toISOString(),
    };
    applyThreadFields(item, thread);
    return item;
  }

  /**
   * Find the main/focused tweet on the page
   */
  function findMainTweetX(): Element | null {
    if (window.location.pathname.includes('/status/')) {
      const articles = document.querySelectorAll('article[data-testid="tweet"]');
      return articles[0] || null;
    }
    return null;
  }

  /**
   * Find all tweet elements on the page
   */
  function findAllTweetsX(): Element[] {
    const articles = Array.from(document.querySelectorAll('article[data-testid="tweet"]'));
    // A quote is sometimes a nested article. It is part of the outer post, not a second item.
    return articles.filter(
      (article) => !article.parentElement?.closest('article[data-testid="tweet"]'),
    );
  }

  /**
   * Get the username from current page URL
   */
  function getCurrentPageUserX(): string {
    const path = window.location.pathname;
    const match = path.match(/^\/([^/]+)/);
    return match ? match[1] : '';
  }

  function normalizedHandles(targetUsers: string[]): string[] {
    if (!targetUsers || !Array.isArray(targetUsers)) return [];
    return targetUsers
      .filter((targetUser) => !!targetUser)
      .map((targetUser) =>
        targetUser.startsWith('@')
          ? targetUser.substring(1).toLowerCase()
          : targetUser.toLowerCase(),
      );
  }

  /**
   * Which timeline the current page shows. Posts and Replies are separate
   * sweeps with separate intervals, because they hold different posts: Posts
   * only shows what the account started, while replies to other people only
   * appear under /with_replies.
   */
  function currentSurfaceX(): 'posts' | 'replies' {
    return /\/with_replies\/?$/i.test(window.location.pathname) ? 'replies' : 'posts';
  }

  /**
   * Storage key for the last-collect timestamp of a surface. Posts keeps the
   * plain `x` key so existing configs and the popup's "Last" time still work.
   */
  function surfaceCollectKeyX(surface: 'posts' | 'replies'): string {
    return surface === 'replies' ? 'x:replies' : 'x';
  }

  /**
   * The Posts tab and the Replies tab both get an automatic sweep, because they
   * hold different posts: Posts only shows what the account started, while
   * replies to other people only appear under /with_replies. Thread detail
   * pages stay popup-only so opening a tweet does not trigger another sweep;
   * status-id identity makes the overlap between the two tabs idempotent.
   */
  function isAutoCollectPage(targetUsers: string[]): boolean {
    const handles = normalizedHandles(targetUsers);
    if (handles.length === 0) return false;
    const parts = window.location.pathname.toLowerCase().split('/').filter(Boolean);
    if (parts.length === 0) return false;
    if (!handles.includes(parts[0])) return false;
    if (parts.length === 1) return true;
    return parts.length === 2 && parts[1] === 'with_replies';
  }

  /**
   * Pages whose timeline contains the target user's posts:
   * /user (Posts), /user/with_replies (All / replies), and /user/status/id (a thread).
   */
  function isTargetURL(targetUsers: string[]): boolean {
    const handles = normalizedHandles(targetUsers);
    if (handles.length === 0) return false;
    const parts = window.location.pathname.split('/').filter(Boolean);
    if (parts.length === 0) return false;
    const handle = parts[0].toLowerCase();
    if (!handles.includes(handle)) return false;
    if (parts.length === 1) return true;
    if (parts.length === 2 && parts[1].toLowerCase() === 'with_replies') return true;
    if (parts.length >= 3 && parts[1].toLowerCase() === 'status' && /^\d+$/.test(parts[2]))
      return true;
    return false;
  }

  /**
   * Filter collected contents by target users
   */
  function filterByTargetUsers(
    contents: CollectedContent[],
    targetUsers: string[],
  ): CollectedContent[] {
    if (!targetUsers || targetUsers.length === 0) return contents;

    const normalizedTargets = targetUsers.map((u) =>
      u.startsWith('@') ? u.substring(1).toLowerCase() : u.toLowerCase(),
    );

    return contents.filter((item) => {
      if (!item.author || !item.author.username) return false;
      const username = item.author.username.toLowerCase();
      return normalizedTargets.includes(username);
    });
  }

  /**
   * Get page info for the popup
   */
  async function getPageInfo(): Promise<PageInfo> {
    const tweets = findAllTweetsX();
    const mainTweet = findMainTweetX();
    const pageUser = getCurrentPageUserX();

    // Get config to check if this is the target page
    const response: any = await new Promise((resolve) => {
      chrome.runtime.sendMessage({ type: 'GET_CONFIG' }, resolve);
    });

    let targetXUsers = response?.config?.targetXUser || [];
    // Handle potential single string (migration fallback)
    if (typeof targetXUsers === 'string') {
      targetXUsers = [targetXUsers];
    }

    const isMatched = isTargetURL(targetXUsers);

    let tweetAuthor = '';
    if (mainTweet) {
      const author = extractAuthorInfoX(mainTweet);
      tweetAuthor = author.username;
    }

    return {
      isTargetPage: isMatched,
      itemCount: tweets.length,
      currentUrl: window.location.href,
      pageIdentifier: pageUser,
      // Additional platform-specific data
      isTweetDetail: window.location.pathname.includes('/status/'),
      hasMainTweet: mainTweet !== null,
      tweetAuthor: tweetAuthor,
    };
  }

  // Listen for messages from popup/background
  chrome.runtime.onMessage.addListener((message, _sender, sendResponse) => {
    if (message.type === 'POP_TO_CONTENT_COLLECT') {
      (async () => {
        const contents = await collectPageTweetsX();
        if (contents.length === 0) {
          sendResponse({ success: false, error: 'No tweets found on page' });
          return;
        }

        // Get config to filter by target users
        const response: any = await new Promise((resolve) => {
          chrome.runtime.sendMessage({ type: 'GET_CONFIG' }, resolve);
        });
        let targetXUsers = response?.config?.targetXUser || [];
        if (typeof targetXUsers === 'string') targetXUsers = [targetXUsers];

        const filteredContents = filterByTargetUsers(contents, targetXUsers);
        if (filteredContents.length === 0) {
          sendResponse({ success: false, error: 'Author is not in target user list' });
          return;
        }

        const pageUID = filteredContents[0].author?.username || getCurrentPageUserX();
        chrome.runtime.sendMessage(
          {
            type: 'CONTENT_TO_BG_PROCESS',
            contents: filteredContents,
            pageUID,
          },
          (response) => {
            sendResponse(response);
          },
        );
      })();
      return true;
    } else if (message.type === 'GET_PAGE_INFO') {
      getPageInfo().then((info) => sendResponse(info));
      return true;
    }
    return true;
  });

  /**
   * Auto-collect on page load if on the target user's profile page
   */
  async function tryAutoCollect(): Promise<void> {
    // 0. Get config and check if target user is configured
    const response: any = await new Promise((resolve) => {
      chrome.runtime.sendMessage({ type: 'GET_CONFIG' }, resolve);
    });

    if (!response || !response.config) return;
    const config = response.config;

    let targetXUsers = config.targetXUser;
    if (typeof targetXUsers === 'string') targetXUsers = [targetXUsers];

    if (!targetXUsers || targetXUsers.length === 0) {
      console.log('[Synapse] Target X user not configured, skipping auto-collect');
      return;
    }

    // 1. Posts and Replies tabs. Thread pages are popup-only.
    if (!isAutoCollectPage(targetXUsers)) {
      return;
    }

    // 2. Check interval, tracked per surface so Posts does not block Replies.
    const surface = currentSurfaceX();
    const interval = config.collectIntervalMinutes ?? 240;
    // Only the Posts surface falls back to the legacy `x` key. Replies has its
    // own key; falling back there would let a just-finished Posts sweep block
    // the first Replies sweep for a whole interval.
    const surfaceKey = surfaceCollectKeyX(surface);
    const lastCollectForSource =
      config.lastCollectTimes?.[surfaceKey] ??
      (surface === 'posts' ? config.lastCollectTimes?.x : undefined);
    const lastCollect = lastCollectForSource ? new Date(lastCollectForSource).getTime() : 0;
    const now = Date.now();

    if (interval > 0 && lastCollect > 0) {
      const minsSinceLast = (now - lastCollect) / (1000 * 60);
      if (minsSinceLast < interval) {
        console.log(
          `[Synapse] Skipping auto-collect for X (${surface}): last collect was ${minsSinceLast.toFixed(2)} mins ago (interval: ${interval}m)`,
        );
        return;
      }
    }

    // 3. Get page elements (Wait for content to load)
    await new Promise((resolve) => setTimeout(resolve, 3000));
    const tweets = findAllTweetsX();

    if (tweets.length === 0) {
      console.log('[Synapse] No tweets found to collect');
      return;
    }

    // 4. Parse and filter content. Same status id is sent once.
    const contents = await collectPageTweetsX();

    const filteredContents = filterByTargetUsers(contents, targetXUsers);
    const pageUID = getCurrentPageUserX();

    if (filteredContents.length === 0) {
      console.log('[Synapse] No matching tweets found to collect');
      return;
    }

    // 5. Send to background for saving
    chrome.runtime.sendMessage(
      {
        type: 'CONTENT_TO_BG_PROCESS',
        contents: filteredContents,
        pageUID,
        source: 'X',
        surface: surfaceKey,
      },
      (response) => {
        if (response?.success) {
          console.log(`[Synapse] Auto-collected ${response.collected} tweets successfully`);
        }
      },
    );
  }

  /**
   * Initialization logic
   *
   * Collection is triggered by:
   * - Initial page load
   * - URL changes (SPA navigation)
   * - Manual collection from popup
   *
   * No scroll-triggered collection.
   */
  // Initialization logic
  chrome.runtime.sendMessage({ type: 'CONTENT_SCRIPT_READY', source: 'x' });
  tryAutoCollect();

  let lastUrl = window.location.href;

  // Listen for URL changes (for SPA navigation)
  const observer = new MutationObserver(() => {
    if (window.location.href !== lastUrl) {
      lastUrl = window.location.href;
      tryAutoCollect();
    }
  });
  observer.observe(document.body, { childList: true, subtree: true });
})();
