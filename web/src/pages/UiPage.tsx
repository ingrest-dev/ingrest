import { TextButton } from "@/components/kit/text-button";
import { useState } from "react";
import { cn } from "@/lib/utils";
import SearchSelect from "@/components/SearchSelect";
import SourceTags from "@/components/SourceTags";
import SuggestInput from "@/components/SuggestInput";
import { asSuggestions } from "@/composables/suggest";
import {
  CircleAlert,
  Copy,
  Database,
  History,
  Network,
  Plus,
  Search,
  Settings,
  Trash2,
  Users,
} from "lucide-react";
import ChoiceTile, { ChoiceGroup } from "@/components/ChoiceTile";
import type { BackupStorageProvider } from "@/api/gen";
import ProviderPicker from "@/components/backups/ProviderPicker";
import CodeView from "@/components/CodeView";
import EmptyRow from "@/components/EmptyRow";
import FormFooter from "@/components/FormFooter";
import FormSection from "@/components/FormSection";
import KpiStrip from "@/components/KpiStrip";
import ListCard from "@/components/ListCard";
import PageHeader from "@/components/PageHeader";
import SegmentedControl from "@/components/SegmentedControl";
import FamilyControl from "@/components/FamilyControl";
import type { IpFamily } from "@/lib/family";
import InterfaceInput from "@/components/InterfaceInput";
import ListenPicker from "@/components/ListenPicker";
import type { HostInterface } from "@/api/gen";
import SettingRow from "@/components/SettingRow";
import StatusDot from "@/components/StatusDot";
import StatusBadge from "@/components/StatusBadge";
import EntityHeader from "@/components/EntityHeader";
import EntityLayout from "@/components/EntityLayout";
import EntitySwitcher from "@/components/EntitySwitcher";
import SectionNav, { SectionMark } from "@/components/SectionNav";
import { Alert, AlertDescription, AlertTitle, ErrorAlert } from "@/components/kit/alert";
import { Badge } from "@/components/kit/badge";
import { Button } from "@/components/ui/button";
import { Card, CardContent } from "@/components/ui/card";
import { Checkbox } from "@/components/ui/checkbox";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
  DialogTrigger,
} from "@/components/kit/dialog";
import { Input } from "@/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/components/kit/select";
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from "@/components/kit/sheet";
import { SheetBody, SheetSection } from "@/components/kit/sheet-layout";
import { Switch } from "@/components/ui/switch";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/components/kit/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/components/kit/tabs";
import {
  TagsInput,
  TagsInputInput,
  TagsInputItem,
  TagsInputItemDelete,
  TagsInputItemText,
} from "@/components/kit/tags-input";
import { Textarea } from "@/components/ui/textarea";

const demoProviders = (
  [
    ["s3-r2", "Cloudflare R2", "object", "s3", true],
    ["sftp", "SFTP server", "server", "sftp", true],
    ["nextcloud", "Nextcloud", "drive", "rclone", false],
    ["local", "Local directory", "local", "local", true],
  ] as const
).map(([id, name, group, kind, native]): BackupStorageProvider => ({
  id,
  name,
  group,
  kind,
  encrypt: !native,
  serial: false,
  features: {
    restic: true,
    archive: native,
    pitr: native,
    free_space: kind === "local",
    protection: kind === "s3",
  },
}));

const demoInterfaces: HostInterface[] = [
  {
    name: "eth0",
    kind: "physical",
    up: true,
    addresses: [
      { address: "192.0.2.10", family: "ipv4" },
      { address: "2001:db8::10", family: "ipv6" },
    ],
  },
  {
    name: "tailscale0",
    kind: "tailscale",
    up: true,
    addresses: [{ address: "100.64.0.2", family: "ipv4" }],
  },
  { name: "wg0", kind: "wireguard", up: false, addresses: [] },
  { name: "lo", kind: "loopback", up: true, addresses: [{ address: "127.0.0.1", family: "ipv4" }] },
];

export default function UiPage() {
  const text = [
    ["text-xs", "10 px, counters on dense badges"],
    ["text-xs", "11 px, captions and small badges"],
    ["text-xs", "12 px, hints and table headings"],
    ["text-xs", "13 px, panel body text"],
    ["text-sm", "14 px, controls and card titles"],
    ["text-sm", "15 px, values in stat rows"],
    ["text-base", "16 px, sheet titles"],
    ["text-2xl", "22 px, KPI values"],
    ["text-2xl", "24 px, page headings"],
  ];
  const colors = [
    "bg-background",
    "bg-background",
    "bg-card",
    "bg-muted/50",
    "bg-muted",
    "bg-accent",
    "bg-primary",
    "bg-secondary",
    "bg-muted/50",
    "bg-terminal",
    "bg-destructive",
    "bg-destructive-bg",
    "bg-warning",
    "bg-warning-bg",
    "bg-success",
    "bg-info",
    "bg-border",
    "bg-input",
  ];
  const inks = [
    "text-foreground",
    "text-foreground/80",
    "text-foreground/90",
    "text-muted-foreground",
    "text-muted-foreground/70",
    "text-destructive-fg",
    "text-warning-fg",
    "text-success",
    "text-info",
  ];
  const radii = [
    "rounded-xs",
    "rounded-sm",
    "rounded-md",
    "rounded-lg",
    "rounded-xl",
    "rounded-full",
  ];
  const buttons = ["default", "secondary", "outline", "ghost", "destructive", "link"] as const;
  const buttonSizes = ["lg", "default", "sm", "xs"] as const;
  const iconSizes = ["icon-lg", "icon", "icon-sm", "icon-xs"] as const;
  const badges = ["default", "secondary", "outline", "ghost", "warning", "destructive"] as const;
  const tones = ["ok", "warn", "err", "off", "busy"] as const;
  const kpis = [
    {
      label: "Requests",
      value: "1.2M",
      sub: "last 24 h",
    },
    {
      label: "Healthy",
      value: 12,
      sub: "of 12",
      tone: "success" as const,
    },
    {
      label: "Expiring",
      value: 3,
      sub: "in 14 days",
      tone: "warning" as const,
    },
    {
      label: "Failed",
      value: 1,
      sub: "last run",
      tone: "destructive" as const,
    },
  ];
  const segments = [
    {
      value: "day",
      label: "Day",
    },
    {
      value: "week",
      label: "Week",
      count: 7,
    },
    {
      value: "month",
      label: "Month",
      disabled: true,
    },
  ];
  const [flag, setFlag] = useState(true);
  const [choice, setChoice] = useState(true);
  const [provider, setProvider] = useState("s3-r2");
  const [segment, setSegment] = useState("week");
  const [family, setFamily] = useState<IpFamily>("any");
  const [listenIfaces, setListenIfaces] = useState<string[]>([]);
  const [listenAddrs, setListenAddrs] = useState(["192.0.2.10", "198.51.100.3"]);
  const [iface, setIface] = useState("");
  const [tags, setTags] = useState(["web", "api"]);
  const [picked, setPicked] = useState("one");
  const pickOptions = ["one", "two", "three", "four", "five", "six", "seven", "eight"].map((v) => ({
    value: v,
    label: `Option ${v}`,
    hint: "hint",
  }));
  const [hinted, setHinted] = useState("");
  const hintOptions = asSuggestions(["main", "develop", "release"]);
  const [sourceTags, setSourceTags] = useState(["@country:FI", "10.0.0.0/8"]);
  const tagOptions = [
    {
      value: "@country:FI",
      label: "Finland",
      hint: "FI",
    },
    {
      value: "@country:DE",
      label: "Germany",
      hint: "DE",
    },
  ];
  const [name, setName] = useState("edge-01");
  const [entitySection, setEntitySection] = useState("databases");
  const [path, setPath] = useState("/srv/sites/web");
  const [config, setConfig] = useState("server_tokens off;\ngzip on;");
  const lines = 'server {\n  listen 443 ssl;\n  server_name example.test;\n  return 200 "ok";\n}';
  return (
    <div className="flex flex-col gap-8">
      <PageHeader title="UI kit" subtitle="Every token, primitive and shared block of the panel." />
      <section className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Text</h2>
        <div className="flex flex-col gap-2">
          {text.map(([name, hint]) => (
            <div key={name} className="flex items-baseline gap-4">
              <span className={cn(name, "w-32 shrink-0")}>{name}</span>
              <span className="text-muted-foreground text-xs">{hint}</span>
            </div>
          ))}
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Colors</h2>
        <div className="grid grid-cols-2 gap-2 sm:grid-cols-3 lg:grid-cols-6">
          {colors.map((color) => (
            <div key={color} className="flex flex-col gap-1">
              <div className={cn(color, "h-10 rounded-md border")} />
              <span className="text-muted-foreground text-xs">{color}</span>
            </div>
          ))}
        </div>
        <div className="flex flex-wrap gap-4">
          {inks.map((ink) => (
            <span key={ink} className={cn(ink, "text-xs")}>
              {ink}
            </span>
          ))}
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Radius</h2>
        <div className="flex flex-wrap gap-3">
          {radii.map((radius) => (
            <div key={radius} className="flex flex-col items-center gap-1">
              <div className={cn(radius, "bg-muted size-14 border")} />
              <span className="text-muted-foreground text-xs">{radius}</span>
            </div>
          ))}
        </div>
      </section>
      <section data-preview="Button" className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Button</h2>
        {buttons.map((variant) => (
          <div key={variant} className="flex flex-wrap items-center gap-2">
            {buttonSizes.map((size) => (
              <Button key={size} variant={variant} size={size}>
                <Plus />
                {variant} {size}
              </Button>
            ))}
          </div>
        ))}
        <div className="flex flex-wrap items-center gap-2">
          {iconSizes.map((size) => (
            <Button key={size} variant="outline" size={size} title={size}>
              <Settings />
            </Button>
          ))}
          <Button variant="ghost" size="icon-sm" title="Quiet">
            <Search />
          </Button>
          <Button variant="ghost" size="icon-sm" title="Delete">
            <Trash2 />
          </Button>
          <Button disabled>Disabled</Button>
          <span className="text-xs">
            Text with an <TextButton>inline link</TextButton>.
          </span>
        </div>
      </section>
      <section data-preview="Fields" className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Fields</h2>
        <div className="flex flex-col gap-3 lg:w-1/3">
          <SearchSelect
            value={picked}
            onValueChange={setPicked}
            options={pickOptions}
            aria-label="Search select"
          />
          <SuggestInput
            value={hinted}
            onValueChange={setHinted}
            options={hintOptions}
            aria-label="Suggest input"
            mono
          />
          <SourceTags
            value={sourceTags}
            onValueChange={setSourceTags}
            options={tagOptions}
            label={(v) => tagOptions.find((o) => o.value === v)?.label ?? v}
            aria-label="Source tags"
          />
          <Input value={name} onChange={(e) => setName(e.target.value)} aria-label="Large" />
          <Input value={name} onChange={(e) => setName(e.target.value)} aria-label="Default" />
          <Input value={name} onChange={(e) => setName(e.target.value)} aria-label="Small" />
          <Select defaultValue="one">
            <SelectTrigger size="sm" aria-label="Small select" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="one">Small select</SelectItem>
            </SelectContent>
          </Select>
        </div>
        <div className="grid grid-cols-1 gap-3 lg:grid-cols-3">
          <Input
            className="font-mono"
            value={path}
            onChange={(e) => setPath(e.target.value)}
            aria-label="Mono"
          />
          <Input placeholder="Placeholder" aria-label="Placeholder" />
          <Input value="Invalid" aria-invalid="true" aria-label="Invalid" />
          <Select defaultValue="one">
            <SelectTrigger aria-label="Select" className="w-full">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="one">First option</SelectItem>
              <SelectItem value="two">Second option</SelectItem>
            </SelectContent>
          </Select>
          <Select defaultValue="one">
            <SelectTrigger aria-label="Mono select" className="w-full font-mono">
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="one">docker@alice</SelectItem>
            </SelectContent>
          </Select>
          <Select>
            <SelectTrigger aria-label="Empty select" className="w-full">
              <SelectValue placeholder="No options" />
            </SelectTrigger>
            <SelectContent />
          </Select>
          <Textarea
            value={config}
            onChange={(e) => setConfig(e.target.value)}
            aria-label="Textarea"
          />
          <Textarea
            className="font-mono"
            value={config}
            onChange={(e) => setConfig(e.target.value)}
            aria-label="Mono textarea"
          />
          <Textarea
            className="font-mono"
            value={config}
            onChange={(e) => setConfig(e.target.value)}
            aria-label="Code textarea"
          />
          <TagsInput value={tags} onValueChange={setTags}>
            {tags.map((tag) => (
              <TagsInputItem key={tag} value={tag}>
                <TagsInputItemText />
                <TagsInputItemDelete />
              </TagsInputItem>
            ))}
            <TagsInputInput placeholder="Add" />
          </TagsInput>
          <label className="text-xs flex items-center gap-2">
            <Checkbox checked={flag} onCheckedChange={(v) => setFlag(v === true)} />
            Checkbox
          </label>
          <label className="text-xs flex items-center gap-2">
            <Switch checked={flag} onCheckedChange={setFlag} />
            Switch
          </label>
        </div>
      </section>
      <section data-preview="Badge" className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Badge</h2>
        <div className="flex flex-wrap items-center gap-2">
          {badges.map((variant) => (
            <Badge key={variant} variant={variant}>
              {variant}
            </Badge>
          ))}
        </div>
        <div className="flex flex-wrap items-center gap-4">
          {tones.map((tone) => (
            <span key={tone} className="text-xs flex items-center gap-2">
              <StatusDot tone={tone} />
              {tone}
            </span>
          ))}
        </div>
        <div className="flex flex-wrap items-center gap-2">
          {tones.map((tone) => (
            <StatusBadge key={tone} tone={tone}>
              {tone}
            </StatusBadge>
          ))}
          <StatusBadge tone="err" detail="1">
            Failed
          </StatusBadge>
          <StatusBadge tone="warn" detail="SIGKILL">
            Killed
          </StatusBadge>
        </div>
      </section>
      <section data-preview="Alert" className="grid grid-cols-1 gap-3 lg:grid-cols-3">
        <Alert>
          <CircleAlert />
          <AlertTitle>Default</AlertTitle>
          <AlertDescription>A neutral message with a detail line.</AlertDescription>
        </Alert>
        <Alert variant="warning">
          <CircleAlert />
          <AlertTitle>Warning</AlertTitle>
          <AlertDescription>Something needs a look soon.</AlertDescription>
        </Alert>
        <Alert variant="destructive">
          <CircleAlert />
          <AlertTitle>Error</AlertTitle>
          <AlertDescription>The action failed and nothing changed.</AlertDescription>
        </Alert>
        <ErrorAlert className="lg:col-span-3">
          {`restore failed: snapshot ${"9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08".repeat(2)} is missing\nthe database was left as it was`}
        </ErrorAlert>
      </section>
      <section className="flex flex-col gap-6">
        <KpiStrip data-preview="KpiStrip" items={kpis} />
        <Card data-preview="Card">
          <CardContent className="text-xs">
            Card content. Section titles sit above the card, as in ListCard below.
          </CardContent>
        </Card>
        <ListCard
          data-preview="ListCard"
          title="List card"
          description="Title and action sit above the card."
          action={
            <Button size="sm" variant="outline">
              Action
            </Button>
          }
        >
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>Name</TableHead>
                <TableHead>State</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              <TableRow>
                <TableCell>web</TableCell>
                <TableCell>
                  <Badge variant="secondary">running</Badge>
                </TableCell>
              </TableRow>
            </TableBody>
          </Table>
        </ListCard>
        <ListCard data-preview="EmptyRow" title="Empty list">
          <EmptyRow
            action={
              <Button size="sm">
                <Plus />
                Add
              </Button>
            }
          >
            Nothing here yet.
          </EmptyRow>
        </ListCard>
      </section>
      <section data-preview="EntityLayout" className="flex flex-col gap-3">
        <h2 className="text-sm font-semibold">Entity page</h2>
        <div className="flex h-[560px] flex-col overflow-hidden rounded-xl border">
          <EntityLayout
            back={{ label: "All instances", to: "/ui" }}
            section={entitySection}
            switcher={
              <EntitySwitcher
                label="Switch instance"
                value="main"
                subtitle="Container · Docker · :5432"
                items={[
                  { key: "main", label: "main", meta: "18.1", tone: "ok" },
                  { key: "staging", label: "staging", meta: "18.1", tone: "off" },
                ]}
                to={() => "/ui"}
              />
            }
            nav={
              <SectionNav
                label="Sections"
                value={entitySection}
                onSelect={setEntitySection}
                mark={(key) =>
                  key === "pitr" ? (
                    <SectionMark kind="ok" />
                  ) : key === "pooler" ? (
                    <SectionMark kind="off" />
                  ) : null
                }
                items={[
                  {
                    key: "databases",
                    icon: Database,
                    label: "Databases",
                    count: 4,
                    heading: "Data",
                  },
                  { key: "roles", icon: Users, label: "Roles", count: 6 },
                  {
                    key: "pitr",
                    icon: History,
                    label: "PITR",
                    hint: "WAL-G",
                    heading: "Components",
                  },
                  { key: "pooler", icon: Network, label: "Pooler", hint: "PgBouncer" },
                  {
                    key: "replication",
                    icon: Copy,
                    label: "Replication",
                    hint: "streaming",
                    disabled: true,
                    title: "Only for instances managed by the panel",
                  },
                ]}
              />
            }
          >
            <EntityHeader
              title="main"
              badges={
                <Badge variant="outline" className="gap-1.5">
                  <StatusDot tone="ok" className="size-1.5" />
                  18.1
                </Badge>
              }
              subtitle="Container · Docker · :5432"
              actions={<Button variant="outline">Action</Button>}
              facts={[
                { k: "Size", v: "2.4 GB" },
                { k: "Connections", v: "34 / 200" },
              ]}
            />
            <ListCard
              icon={entitySection === "pitr" ? History : undefined}
              title={
                entitySection === "pitr" ? (
                  <>
                    Point-in-time recovery
                    <Badge variant="outline" className="font-mono">
                      WAL-G
                    </Badge>
                    <StatusBadge tone="ok">Working</StatusBadge>
                  </>
                ) : (
                  "Databases"
                )
              }
              description={entitySection === "pitr" ? "A part with its own state." : undefined}
              action={<Button variant="outline">Configure</Button>}
            >
              <EmptyRow>Section content.</EmptyRow>
            </ListCard>
          </EntityLayout>
        </div>
      </section>
      <section className="flex flex-col gap-3">
        <FormSection
          data-preview="FormSection"
          title="Form section"
          description="Settings rows with a footer."
          footer={<FormFooter dirty={true} />}
        >
          <SettingRow label="Name" hint="A hint under the label." htmlFor="ui-name">
            <Input id="ui-name" value={name} onChange={(e) => setName(e.target.value)} />
          </SettingRow>
          <SettingRow label="Enabled" hint="A switch on the right.">
            <Switch checked={flag} onCheckedChange={setFlag} aria-label="Enabled" />
          </SettingRow>
          <SettingRow label="With an error" error="The value is not valid.">
            <Input aria-label="With an error" aria-invalid="true" />
          </SettingRow>
        </FormSection>
        <FormSection
          title="Edge block"
          description="Reviewed in a diff before it applies."
          footer={<FormFooter dirty={true} cancelLabel="Discard" saveLabel="Check and apply" />}
        >
          <SettingRow label="Zone" hint="Changes go through a dry run.">
            <Input aria-label="Zone" defaultValue="shared" />
          </SettingRow>
        </FormSection>
        <div data-preview="SegmentedControl" className="flex flex-wrap items-center gap-3">
          <SegmentedControl value={segment} onValueChange={setSegment} options={segments} />
          <SegmentedControl
            value={segment}
            onValueChange={setSegment}
            options={segments}
            size="sm"
          />
        </div>
        <div data-preview="ListenPicker" className="grid gap-6 lg:grid-cols-2">
          <ListenPicker
            mode="interface"
            interfaces={demoInterfaces}
            value={listenIfaces}
            onValueChange={setListenIfaces}
            family={family}
            onFamilyChange={setFamily}
          />
          <ListenPicker
            mode="address"
            interfaces={demoInterfaces}
            value={listenAddrs}
            onValueChange={setListenAddrs}
            family={family}
            onFamilyChange={setFamily}
            custom
          />
        </div>
        <div data-preview="FamilyControl" className="flex flex-wrap items-center gap-3">
          <FamilyControl value={family} onValueChange={setFamily} />
          <InterfaceInput
            value={iface}
            onValueChange={setIface}
            aria-label="Interface"
            className="w-48"
          />
        </div>
        <ChoiceGroup
          data-preview="ChoiceTile"
          value={choice ? "on" : "off"}
          onValueChange={(v) => setChoice(v === "on")}
          className="grid-cols-1 gap-3 sm:grid-cols-2"
        >
          <ChoiceTile value="on" label="Selected" sub="Tint and a check" />
          <ChoiceTile value="off" label="Not selected" sub="An empty circle" />
        </ChoiceGroup>
        <div data-preview="ProviderPicker" className="max-w-sm">
          <ProviderPicker providers={demoProviders} value={provider} onValueChange={setProvider} />
        </div>
      </section>
      <section data-preview="Tabs" className="flex flex-col gap-3">
        <Tabs defaultValue="one">
          <TabsList variant="line">
            <TabsTrigger value="one">Line tab</TabsTrigger>
            <TabsTrigger value="two">Another</TabsTrigger>
          </TabsList>
          <TabsContent value="one">
            <CodeView text={lines} language="nginx" />
          </TabsContent>
          <TabsContent value="two" className="text-xs">
            Second tab.
          </TabsContent>
        </Tabs>
      </section>
      <section className="flex flex-wrap gap-2">
        <Dialog>
          <DialogTrigger render={<Button variant="outline" />}>Dialog</DialogTrigger>
          <DialogContent>
            <DialogHeader>
              <DialogTitle>Dialog title</DialogTitle>
              <DialogDescription>Dialogs pass only a width.</DialogDescription>
            </DialogHeader>
            <Input
              value={name}
              onChange={(e) => setName(e.target.value)}
              aria-label="Dialog field"
            />
            <DialogFooter>
              <Button>Save</Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
        <Sheet>
          <SheetTrigger render={<Button variant="outline" />}>Sheet</SheetTrigger>
          <SheetContent>
            <SheetHeader>
              <SheetTitle>Sheet title</SheetTitle>
              <SheetDescription>Layout lives in the primitives.</SheetDescription>
            </SheetHeader>
            <SheetBody>
              <SheetSection title="Section">
                <Input
                  value={name}
                  onChange={(e) => setName(e.target.value)}
                  aria-label="Sheet field"
                />
              </SheetSection>
            </SheetBody>
          </SheetContent>
        </Sheet>
      </section>
    </div>
  );
}
