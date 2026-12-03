import { useTranslation } from "react-i18next";
import { queries } from "@/queries";
import { useRouter } from "@/lib/nav";
import {
  ChevronsUpDown,
  KeyRound,
  Languages,
  LogOut,
  MonitorSmartphone,
  ShieldCheck,
  SunMoon,
  UserRound,
} from "lucide-react";
import { useQuery } from "@tanstack/react-query";
import { logout } from "@/api/gen";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuGroup,
  DropdownMenuLabel,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuSubTrigger,
  DropdownMenuTrigger,
} from "@/components/kit/dropdown-menu";
import { Avatar, AvatarFallback } from "@/components/ui/avatar";
import {
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  useSidebar,
} from "@/components/ui/sidebar";
import { notifyError } from "@/composables/feedback";
import { endSession } from "@/composables/signOut";
import { useTheme, type ThemePref } from "@/composables/theme";
import { locales, setLocale, type Locale } from "@/i18n";
import { themeLabels } from "@/components/ThemeSelect";

export default function UserMenu() {
  const { t, i18n } = useTranslation();
  const locale = i18n.language;
  const router = useRouter();
  const theme = useTheme();
  const { isMobile } = useSidebar();
  const account = useQuery(queries.account());
  const name = account.data?.username ?? "";
  const initials = name.slice(0, 2).toUpperCase();
  const method = account.data?.passkeys
    ? t("shell.passkey")
    : account.data?.totp_enabled
      ? t("shell.totp")
      : t("shell.password");
  async function signOut() {
    try {
      await logout();
    } catch (err) {
      notifyError(err);
    }
    endSession(router.replace);
  }
  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger
            render={
              <SidebarMenuButton
                size="lg"
                className="data-popup-open:bg-sidebar-accent data-popup-open:text-sidebar-accent-foreground"
              />
            }
          >
            <Avatar className="size-8 rounded-lg">
              <AvatarFallback className="bg-border rounded-lg text-xs font-semibold">
                {initials}
              </AvatarFallback>
            </Avatar>
            <span className="grid flex-1 text-left leading-tight">
              <span className="truncate text-xs font-medium">{name}</span>
              <span className="text-muted-foreground truncate text-xs">
                {t("shell.owner")}
                {" · "}
                {method}
              </span>
            </span>
            <ChevronsUpDown className="text-muted-foreground ml-auto size-4" />
          </DropdownMenuTrigger>
          <DropdownMenuContent
            side={isMobile ? "bottom" : "right"}
            align="end"
            sideOffset={4}
            className="w-(--anchor-width) min-w-60 rounded-lg"
          >
            <DropdownMenuGroup>
              <DropdownMenuLabel className="flex items-center gap-2 font-normal">
                <Avatar className="size-8 rounded-lg">
                  <AvatarFallback className="rounded-lg text-xs font-semibold">
                    {initials}
                  </AvatarFallback>
                </Avatar>
                <span className="flex min-w-0 flex-col leading-tight">
                  <span className="font-medium">{name}</span>
                  <span className="text-muted-foreground text-xs">{t("shell.owner")}</span>
                </span>
              </DropdownMenuLabel>
            </DropdownMenuGroup>
            <DropdownMenuSeparator />
            <DropdownMenuItem
              onClick={() => {
                void router.push("/settings");
              }}
            >
              <UserRound />
              {t("shell.profile")}
            </DropdownMenuItem>
            <DropdownMenuItem
              onClick={() => {
                void router.push("/settings#security");
              }}
            >
              <ShieldCheck />
              {t("settings.sections.security")}
            </DropdownMenuItem>
            <DropdownMenuItem
              onClick={() => {
                void router.push("/settings#sessions");
              }}
            >
              <MonitorSmartphone />
              {t("settings.sections.sessions")}
            </DropdownMenuItem>
            <DropdownMenuItem
              onClick={() => {
                void router.push("/tokens");
              }}
            >
              <KeyRound />
              {t("nav.api")}
            </DropdownMenuItem>
            <DropdownMenuSeparator />
            <DropdownMenuSub>
              <DropdownMenuSubTrigger>
                <SunMoon />
                <span className="flex-1">{t("nav.theme")}</span>
                <span className="text-muted-foreground">{t(themeLabels[theme.pref])}</span>
              </DropdownMenuSubTrigger>
              <DropdownMenuSubContent>
                <DropdownMenuRadioGroup
                  value={theme.pref}
                  onValueChange={(v) => theme.setPref(v as ThemePref)}
                >
                  {(Object.keys(themeLabels) as ThemePref[]).map((v) => (
                    <DropdownMenuRadioItem key={v} value={v}>
                      {t(themeLabels[v])}
                    </DropdownMenuRadioItem>
                  ))}
                </DropdownMenuRadioGroup>
              </DropdownMenuSubContent>
            </DropdownMenuSub>
            <DropdownMenuSub>
              <DropdownMenuSubTrigger>
                <Languages />
                <span className="flex-1">{t("nav.language")}</span>
                <span className="text-muted-foreground">
                  {locales.find((l) => l.code === locale)?.label}
                </span>
              </DropdownMenuSubTrigger>
              <DropdownMenuSubContent>
                <DropdownMenuRadioGroup
                  value={locale}
                  onValueChange={(v) => void setLocale(v as Locale)}
                >
                  {locales.map((l) => (
                    <DropdownMenuRadioItem key={l.code} value={l.code}>
                      {l.label}
                    </DropdownMenuRadioItem>
                  ))}
                </DropdownMenuRadioGroup>
              </DropdownMenuSubContent>
            </DropdownMenuSub>
            <DropdownMenuSeparator />
            <DropdownMenuItem onClick={signOut}>
              <LogOut />
              {t("nav.logout")}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  );
}
