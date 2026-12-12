import { useState } from "react";
import type { Settings, SettingsResult } from "@bindings";
import { Button, Form, Row, Section, Switch, Value } from "../components/controls";
import { isLinux, report } from "../lib";
import { ValueSheet } from "./ConnectionTab";

/**
 * App-wide settings. Unlike the Connection tab's, these are the same for every
 * organization and account. Settings apply as soon as they change, like the
 * macOS app.
 */
export function GeneralTab({
  settings,
  apply,
}: {
  settings: Settings;
  apply: (patch: Partial<Settings>) => Promise<SettingsResult>;
}) {
  const disabled = settings.disabled;
  const toggle = (patch: Partial<Settings>) => report(apply(patch));
  const [editingInbox, setEditingInbox] = useState(false);

  return (
    <Form>
      {disabled && <AdministratorNotice />}

      <Section header="Startup">
        <Row title="Start at Login" description={`Starts Drivetek Connect when you sign in${isLinux ? "" : " to Windows"}.`}>
          <Switch
            label="Start at Login"
            checked={settings.openAtLogin}
            disabled={disabled}
            // Turning off start at login also turns off connect at start.
            onChange={(v) => toggle({ openAtLogin: v, autoConnect: v ? settings.autoConnect : false })}
          />
        </Row>
        <Row
          title="Connect at Start"
          description="Connects the tunnel whenever Drivetek Connect starts. Also opens Drivetek Connect at sign-in."
        >
          <Switch
            label="Connect at Start"
            checked={settings.autoConnect}
            disabled={disabled}
            // Connect at start implies start at login.
            onChange={(v) => toggle({ autoConnect: v, openAtLogin: v ? true : settings.openAtLogin })}
          />
        </Row>
      </Section>

      <Section header="Menu">
        <Row title="Show Resources" description="Lists the private resources you can access in the Drivetek Connect menu.">
          <Switch
            label="Show Resources"
            checked={settings.showResources}
            disabled={disabled}
            onChange={(v) => toggle({ showResources: v })}
          />
        </Row>
      </Section>

      <Section header="Drop">
        <Row title="Drop" description={settings.dropStatus}>
          <Switch
            label="Drop"
            checked={settings.dropEnabled}
            disabled={disabled}
            onChange={(v) => toggle({ dropEnabled: v })}
          />
        </Row>
        <Row title="Inbox Name" description="Other devices send files to this name.">
          <Value>{settings.dropInbox || settings.dropInboxDefault}</Value>
          <Button size="small" disabled={disabled || !settings.dropEnabled} onClick={() => setEditingInbox(true)}>
            Set...
          </Button>
        </Row>
      </Section>

      <Section header="Updates">
        <Row
          title="Automatically Download and Install Updates"
          description={
            settings.autoDownloadUpdatesUnavailable ||
            "Downloads updates in the background and installs them the next time Drivetek Connect quits or starts."
          }
        >
          <Switch
            label="Automatically Download and Install Updates"
            checked={settings.autoDownloadUpdates && !settings.autoDownloadUpdatesUnavailable}
            disabled={disabled || !!settings.autoDownloadUpdatesUnavailable}
            onChange={(v) => toggle({ autoDownloadUpdates: v })}
          />
        </Row>
      </Section>

      {editingInbox && (
        <ValueSheet
          title="Inbox Name:"
          initial={settings.dropInbox}
          placeholder={settings.dropInboxDefault}
          hint="Lowercase letters, digits, dots, dashes and underscores. Leave empty to use this computer's name."
          resetLabel="Use Computer Name"
          resetValue=""
          resetSaves
          onClose={() => setEditingInbox(false)}
          onSave={(v) => apply({ dropInbox: v })}
          field="dropInbox"
        />
      )}
    </Form>
  );
}

/** Shown on both tabs when an administrator has turned off user settings. */
export function AdministratorNotice() {
  return (
    <div className="rounded-[10px] border border-mac-group-border bg-mac-group px-3 py-2 text-[12px] text-mac-secondary">
      These settings are managed by your administrator.
    </div>
  );
}
