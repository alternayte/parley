import { h, render, type ComponentChild } from "preact";
import type { ParleyClient } from "@parley/client";
import { current, subscribe } from "./runtime.ts";
import { injectStyles } from "./styles.ts";
import { ChannelView } from "./ui/Channel.tsx";
import { Inbox } from "./ui/Inbox.tsx";
import { Launcher } from "./ui/Launcher.tsx";
import { NotificationList } from "./ui/Notifications.tsx";
import { NotReady, Root } from "./ui/Root.tsx";

/** A light-DOM custom element that renders a Preact view when Parley.init has a client. */
abstract class ParleyElement extends HTMLElement {
  #unsubscribe?: () => void;
  #client?: ParleyClient;

  abstract view(client: ParleyClient): ComponentChild;
  bare = false;

  connectedCallback(): void {
    injectStyles();
    this.#unsubscribe = subscribe(() => {
      if (current().client !== this.#client) this.update();
    });
    this.update();
  }

  disconnectedCallback(): void {
    this.#unsubscribe?.();
    render(null, this);
  }

  attributeChangedCallback(): void {
    if (this.isConnected) this.update();
  }

  update(): void {
    const client = current().client;
    this.#client = client;
    render(h(Root, { bare: this.bare, children: client ? this.view(client) : h(NotReady, {}) }), this);
  }
}

export class ParleyInbox extends ParleyElement {
  static observedAttributes = ["cid"];
  view(client: ParleyClient): ComponentChild {
    return h(Inbox, { client, initial: this.getAttribute("cid") ?? undefined });
  }
}

export class ParleyChannel extends ParleyElement {
  static observedAttributes = ["cid"];
  view(client: ParleyClient): ComponentChild {
    const cid = this.getAttribute("cid");
    return cid ? h(ChannelView, { client, cid, key: cid }) : h(NotReady, {});
  }
}

export class ParleyLauncher extends ParleyElement {
  override bare = true;
  view(client: ParleyClient): ComponentChild {
    return h(Launcher, { client });
  }
}

export class ParleyNotifications extends ParleyElement {
  view(client: ParleyClient): ComponentChild {
    return h(NotificationList, { client });
  }
}

/** Registers the custom elements once. */
export function defineElements(): void {
  if (typeof customElements === "undefined") return;
  const defs: [string, CustomElementConstructor][] = [
    ["parley-inbox", ParleyInbox],
    ["parley-channel", ParleyChannel],
    ["parley-launcher", ParleyLauncher],
    ["parley-notifications", ParleyNotifications],
  ];
  for (const [name, ctor] of defs) if (!customElements.get(name)) customElements.define(name, ctor);
}
