import type { Notification, ParleyClient } from "@parley/client";
import type { JSX } from "preact";
import { useEffect, useState } from "preact/hooks";
import { errorText, useRuntime, useStore, useT } from "./hooks.ts";
import { Avatar, formatTime } from "./text.tsx";

/** Only http and https links open from a notification (SI-14). */
function safeURL(url?: string): string | undefined {
  return url && /^https?:\/\//i.test(url) ? url : undefined;
}

/**
 * The user's in-app notifications, newest first. Opening the list marks every notification seen; opening one marks
 * it read.
 */
export function NotificationList({ client }: { client: ParleyClient }): JSX.Element {
  const t = useT();
  const { locale } = useRuntime();
  const snap = useStore(client);
  const [error, setError] = useState<string>();
  const [loading, setLoading] = useState(true);
  const st = snap.notifications;

  useEffect(() => {
    let live = true;
    client
      .loadNotifications({ limit: 30 })
      .then(() => client.markNotificationsSeen("all"))
      .catch((err) => live && setError(errorText(err)))
      .finally(() => live && setLoading(false));
    return () => {
      live = false;
    };
  }, [client]);

  const act = (p: Promise<unknown>) => p.catch((err) => setError(errorText(err)));
  const open = (n: Notification) => {
    if (!n.read_at) void act(client.markNotificationsRead([n.id]));
  };

  return (
    <section class="pl-ntf" aria-label={t("notifications.label")}>
      <div class="pl-ntf-head">
        <h2>{t("notifications.label")}</h2>
        <button type="button" class="pl-ghost" disabled={st.unread === 0} onClick={() => act(client.markNotificationsRead("all"))}>
          {t("notifications.readAll")}
        </button>
      </div>
      {error && (
        <p class="pl-alert" role="alert">
          {t("error.generic", { reason: error })}
        </p>
      )}
      {!loading && st.items.length === 0 && <p class="pl-note">{t("notifications.empty")}</p>}
      <ul class="pl-ntf-list">
        {st.items.map((n) => {
          const href = safeURL(n.url);
          const body = (
            <>
              {n.actor ? (
                <Avatar name={n.actor.name} image={n.actor.image} level={n.actor.level} remote={!n.cid} />
              ) : (
                <span class="pl-av pl-av-sys" aria-hidden="true">
                  <svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2">
                    <path d="M18 8a6 6 0 10-12 0c0 7-3 9-3 9h18s-3-2-3-9M13.7 21a2 2 0 01-3.4 0" />
                  </svg>
                </span>
              )}
              <span class="pl-item-t">
                <span class="pl-item-n">
                  <span>{n.title}</span>
                  <span class="pl-time">{formatTime(n.created_at, locale)}</span>
                </span>
                {n.body && <span class="pl-ntf-body">{n.body}</span>}
              </span>
            </>
          );
          return (
            <li key={n.id} class="pl-ntf-row" data-read={n.read_at ? "true" : "false"}>
              {!n.read_at && <span class="pl-dot" role="img" aria-label={t("notifications.unread")} />}
              {href ? (
                <a class="pl-item pl-ntf-item" href={href} target="_blank" rel="noopener noreferrer nofollow" onClick={() => open(n)}>
                  {body}
                </a>
              ) : (
                <button type="button" class="pl-item pl-ntf-item" onClick={() => open(n)}>
                  {body}
                </button>
              )}
              <button
                type="button"
                class="pl-ghost pl-ntf-del"
                aria-label={t("notifications.delete", { title: n.title })}
                onClick={() => act(client.deleteNotification(n.id))}
              >
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" aria-hidden="true">
                  <path d="M18 6L6 18M6 6l12 12" />
                </svg>
              </button>
            </li>
          );
        })}
      </ul>
      {st.next && (
        <button type="button" class="pl-older pl-ntf-more" onClick={() => act(client.loadNotifications({ cursor: st.next, limit: 30 }))}>
          {t("notifications.more")}
        </button>
      )}
    </section>
  );
}
