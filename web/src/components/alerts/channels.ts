import { queryOptions } from "@tanstack/react-query";
import {
  Bell,
  Mail,
  MessagesSquare,
  Send,
  Smartphone,
  Webhook,
  type LucideIcon,
} from "lucide-react";
import { listAlertChannelServices, type AlertChannel, type ChannelServiceField } from "@/api/gen";
import { i18n, tx } from "@/i18n";

const icons: Record<string, LucideIcon> = {
  telegram: Send,
  smtp: Mail,
  ntfy: Smartphone,
  slack: MessagesSquare,
  discord: MessagesSquare,
  matrix: MessagesSquare,
  teams: MessagesSquare,
  mattermost: MessagesSquare,
  rocketchat: MessagesSquare,
  zulip: MessagesSquare,
  googlechat: MessagesSquare,
  generic: Webhook,
};

export const primaryFields: Record<string, string[]> = {
  telegram: ["token", "chats"],
  smtp: ["host", "port", "username", "password", "fromaddress", "toaddresses"],
  ntfy: ["host", "topic", "token"],
  slack: ["token", "channel"],
  discord: ["webhookid", "token"],
  matrix: ["host", "user", "password", "rooms"],
  gotify: ["host", "token"],
  pushover: ["user", "token"],
  teams: ["host"],
  generic: ["url", "token", "method"],
};

export const newFields: Record<string, Record<string, string>> = {
  smtp: { port: "587", requirestarttls: "Yes" },
};

export function channelServicesQuery() {
  return queryOptions({
    queryKey: ["alerts", "channel-services"],
    queryFn: async () => (await listAlertChannelServices()).data.services,
    staleTime: Infinity,
  });
}

export function channelIcon(service: string): LucideIcon {
  return icons[service] ?? Bell;
}

export function serviceLabel(service: string) {
  return tx(`alerts.channel.services.${service}`, {
    defaultValue: service.charAt(0).toUpperCase() + service.slice(1),
  });
}

export function serviceHint(service: string) {
  return tx(`alerts.channel.serviceHints.${service}`, { defaultValue: "" });
}

export function fieldLabel(service: string, f: ChannelServiceField) {
  return tx(`alerts.channel.fields.${service}.${f.key}`, { defaultValue: f.key });
}

export function fieldHint(service: string, f: ChannelServiceField) {
  const key = `alerts.channel.fieldHints.${service}.${f.key}`;
  return i18n.exists(key) ? tx(key) : f.description || undefined;
}

export function channelSummary(c: AlertChannel) {
  const f = c.fields ?? {};
  const service = (c.service as string | undefined) ?? "";
  const main: Record<string, string | undefined> = {
    telegram: f.chats,
    smtp: f.toaddresses && `${f.host} → ${f.toaddresses}`,
    ntfy: `${f.host || "ntfy.sh"}/${f.topic ?? ""}`,
    slack: f.channel,
    matrix: f.rooms && `${f.host} · ${f.rooms}`,
    gotify: f.host,
    generic: c.host,
  };
  const first = Object.entries(f).find(([, v]) => v)?.[1];
  return [serviceLabel(service), main[service] ?? first].filter(Boolean).join(" · ");
}
