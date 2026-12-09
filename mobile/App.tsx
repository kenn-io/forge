import { useEffect, useRef, useState } from "react";
import {
  ActivityIndicator,
  Alert,
  BackHandler,
  KeyboardAvoidingView,
  Linking,
  Platform,
  Pressable,
  ScrollView,
  StyleSheet,
  Switch,
  Text,
  TextInput,
  useColorScheme,
  useWindowDimensions,
  View,
} from "react-native";
import * as SecureStore from "expo-secure-store";
import { StatusBar } from "expo-status-bar";
import { SafeAreaProvider, SafeAreaView } from "react-native-safe-area-context";
import { WebView } from "react-native-webview";
import {
  isForgePageURL,
  isServerURL,
  kennConnectLink,
  kennLinkPage,
  readConnection,
  serverURL,
  type Connection,
} from "./connection";
import { embeddedPage } from "./embedded-page";

const storageKey = "forge.connection";
const emptyConnection: Connection = { server: "", token: "", desktop: false };
// Match Forge's quiet palette; native controls follow the OS color scheme.
const palettes = {
  light: {
    background: "#bfccdc",
    surface: "#cdd8e6",
    text: "#212a38",
    muted: "#4a5362",
    border: "#9fadc1",
    accent: "#245c9f",
    onAccent: "#ffffff",
    error: "#9f2536",
  },
  dark: {
    background: "#0f1012",
    surface: "#141518",
    text: "#e6edf3",
    muted: "#a0a9b5",
    border: "#33363c",
    accent: "#8cbcff",
    onAccent: "#0f1012",
    error: "#ff9da7",
  },
};

export default function App() {
  return (
    <SafeAreaProvider>
      <ForgeApp />
    </SafeAreaProvider>
  );
}

function ForgeApp() {
  const dark = useColorScheme() === "dark";
  const colors = palettes[dark ? "dark" : "light"];
  const { width, height } = useWindowDimensions();
  const tablet = Math.min(width, height) >= 600;
  const [draft, setDraft] = useState<Connection>(emptyConnection);
  const [connection, setConnection] = useState<Connection | null>(null);
  const [source, setSource] = useState<{ html: string; baseUrl: string } | null>(null);
  const [ready, setReady] = useState(false);
  const [saving, setSaving] = useState(false);
  const [error, setError] = useState("");
  const [pageError, setPageError] = useState("");
  const [canGoBack, setCanGoBack] = useState(false);
  // The form holds a server from a connect link, which the user has not
  // confirmed. Startup reads the ref, which a link may set while it waits.
  const [linked, setLinked] = useState(false);
  const linkOffer = useRef(false);
  const webview = useRef<WebView>(null);
  // A kenn:// page that arrived while no Forge page was showing. Connect and
  // Retry open it until the connection closes, so a failed load keeps it.
  const pendingPage = useRef<string | null>(null);

  useEffect(() => {
    let mounted = true;
    async function restore() {
      // Wait for both, so the link that started the app opens on the saved
      // connection whichever arrives first. A link delivered meanwhile is newer.
      const [saved, link] = await Promise.allSettled([
        SecureStore.getItemAsync(storageKey),
        Linking.getInitialURL(),
      ]);
      if (!mounted) return;
      if (link.status === "fulfilled" && link.value && !pendingPage.current) openKennLink(link.value);
      try {
        if (saved.status === "rejected") throw saved.reason;
        const restored = saved.value ? readConnection(saved.value) : null;
        // A connect link waits for the user; it keeps its server and token.
        if (restored && linkOffer.current) setDraft((current) => ({ ...current, desktop: restored.desktop }));
        else if (restored) openConnection(restored);
      } catch {
        setError("Could not read the saved connection. Enter your server again.");
      } finally {
        setReady(true);
      }
    }
    void restore();
    return () => {
      mounted = false;
    };
  }, []);

  useEffect(() => {
    const subscription = Linking.addEventListener("url", ({ url }) => openKennLink(url));
    return () => subscription.remove();
  }, [connection, pageError]);

  useEffect(() => {
    const subscription = BackHandler.addEventListener("hardwareBackPress", () => {
      if (!connection) return false;
      if (canGoBack && !pageError) webview.current?.goBack();
      else disconnect();
      return true;
    });
    return () => subscription.remove();
  }, [connection, canGoBack, pageError]);

  function offerLink(offered: boolean) {
    linkOffer.current = offered;
    setLinked(offered);
  }

  function disconnect() {
    pendingPage.current = null;
    setConnection(null);
    setSource(null);
    setCanGoBack(false);
    setPageError("");
  }

  async function connect() {
    setError("");
    setSaving(true);
    try {
      const next = { ...draft, server: serverURL(draft.server), token: draft.token.trim() };
      await SecureStore.setItemAsync(storageKey, JSON.stringify(next));
      openConnection(next);
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : "Could not save the connection. Try again.");
    } finally {
      setSaving(false);
    }
  }

  function openConnection(next: Connection) {
    offerLink(false);
    setDraft(next);
    setPageError("");
    setCanGoBack(false);
    setSource(embeddedPage(next, tablet, pendingPage.current ?? undefined));
    setConnection(next);
  }

  async function forget() {
    try {
      await SecureStore.deleteItemAsync(storageKey);
      setDraft(emptyConnection);
      setError("");
      offerLink(false);
    } catch {
      setError("Could not remove the saved connection. Try again.");
    }
  }

  function showPage(url: string) {
    // Keep the bundled document and its Back history.
    webview.current?.injectJavaScript(`
      history.pushState({ __forgeURL: ${JSON.stringify(url)} }, "", ${JSON.stringify(url)});
      window.dispatchEvent(new PopStateEvent("popstate"));
      true;
    `);
  }

  function openKennLink(link: string) {
    const offer = kennConnectLink(link);
    if (offer) {
      if ("error" in offer) {
        Alert.alert("Could not open link", offer.error);
        return;
      }
      // Never connect from a link. The token always comes from the link, so a
      // saved token is never sent to the linked server.
      disconnect();
      setDraft((current) => ({ ...current, server: offer.server, token: offer.token }));
      setError("");
      offerLink(true);
      return;
    }
    const result = kennLinkPage(link);
    if ("error" in result) {
      Alert.alert("Could not open link", result.error);
      return;
    }
    if (connection && !pageError) showPage(connection.server + result.page);
    else pendingPage.current = result.page;
  }

  function openExternal(target: string) {
    if (/^kenn:/i.test(target)) {
      openKennLink(target);
      return;
    }
    // Only web links leave the app. The bootstrap token never goes to another app.
    try {
      const url = new URL(target);
      if (!["https:", "http:"].includes(url.protocol) || url.searchParams.has("auth_token")) return;
      void Linking.openURL(url.toString()).catch(() =>
        Alert.alert("Could not open link", "Try again from your browser."),
      );
    } catch {
      /* A malformed navigation is not a web link. */
    }
  }

  const button = (label: string, action: () => void, primary = false, disabled = false) => (
    <Pressable
      accessibilityRole="button"
      disabled={disabled}
      onPress={action}
      style={({ pressed }) => [
        styles.button,
        {
          backgroundColor: primary ? colors.accent : colors.surface,
          borderColor: colors.border,
          opacity: pressed || disabled ? 0.6 : 1,
        },
      ]}
    >
      <Text style={[styles.buttonText, { color: primary ? colors.onAccent : colors.text }]}>{label}</Text>
    </Pressable>
  );

  return (
    <SafeAreaView style={[styles.root, { backgroundColor: colors.background }]}>
      <StatusBar style={dark ? "light" : "dark"} />
      {!ready ? (
        <ActivityIndicator style={styles.center} color={colors.accent} accessibilityLabel="Loading connection" />
      ) : connection && source ? (
        <>
          {pageError ? (
            <View style={styles.failure}>
              <Text accessibilityRole="header" style={[styles.heading, { color: colors.text }]}>
                Could not open Forge
              </Text>
              <Text accessibilityRole="alert" style={[styles.body, { color: colors.muted }]}>
                {pageError}
              </Text>
              {button(
                "Retry",
                () => {
                  setPageError("");
                  setSource(embeddedPage(connection, tablet, pendingPage.current ?? undefined));
                },
                true,
              )}
              {button("Edit connection", disconnect)}
            </View>
          ) : (
            <WebView
              ref={webview}
              source={source}
              style={{ backgroundColor: colors.background }}
              incognito
              originWhitelist={["http://*", "https://*", "about:*", "data:*", "kenn://*"]}
              allowsBackForwardNavigationGestures
              contentMode={connection.desktop && tablet ? "desktop" : "mobile"}
              startInLoadingState
              renderLoading={() => (
                <ActivityIndicator
                  style={[StyleSheet.absoluteFill, { backgroundColor: colors.background }]}
                  color={colors.accent}
                  accessibilityLabel="Connecting"
                />
              )}
              onNavigationStateChange={(state) => {
                setCanGoBack(state.canGoBack);
              }}
              onShouldStartLoadWithRequest={(request) => {
                if (request.url === "about:blank") return true;
                if (request.isTopFrame === false) {
                  return isServerURL(request.url, connection.server) || /^(data|about):/.test(request.url);
                }
                if (isForgePageURL(request.url, connection.server)) {
                  showPage(request.url);
                  return false;
                }
                openExternal(request.url);
                return false;
              }}
              onMessage={(event) => {
                try {
                  const message = JSON.parse(event.nativeEvent.data);
                  if (message.type === "connection-error" && typeof message.message === "string") {
                    setPageError(message.message);
                  } else if (message.type === "connection-settings") {
                    disconnect();
                  }
                } catch {
                  // Other web messages do not change the native connection screen.
                }
              }}
              onOpenWindow={(event) => openExternal(event.nativeEvent.targetUrl)}
              onError={() =>
                setPageError("Check the server address and your network or Tailscale connection, then retry.")
              }
              onRenderProcessGone={() => setPageError("The web view stopped. Retry to reconnect to Forge.")}
              onContentProcessDidTerminate={() => setPageError("The web view stopped. Retry to reconnect to Forge.")}
            />
          )}
        </>
      ) : (
        <KeyboardAvoidingView style={styles.root} behavior={Platform.OS === "ios" ? "padding" : undefined}>
          <ScrollView contentContainerStyle={styles.setup} keyboardShouldPersistTaps="handled">
            <View style={styles.form}>
              <Text accessibilityRole="header" style={[styles.heading, { color: colors.text }]}>
                Connect to Forge
              </Text>
              <Text style={[styles.body, { color: colors.muted }]}>Your workspaces and agents, on your server.</Text>
              {linked && (
                <Text accessibilityRole="alert" style={[styles.body, { color: colors.text }]}>
                  A link filled in this server. Connect only if you trust it.
                </Text>
              )}
              <View style={styles.field}>
                <Text style={[styles.label, { color: colors.text }]}>Server URL</Text>
                <TextInput
                  accessibilityLabel="Server URL"
                  value={draft.server}
                  onChangeText={(server) => setDraft({ ...draft, server })}
                  placeholder="https://forge.example.ts.net"
                  placeholderTextColor={colors.muted}
                  keyboardType="url"
                  autoCapitalize="none"
                  autoCorrect={false}
                  autoComplete="off"
                  style={[
                    styles.input,
                    { color: colors.text, backgroundColor: colors.surface, borderColor: colors.border },
                  ]}
                />
                <Text style={[styles.hint, { color: colors.muted }]}>
                  Use the address you open in a browser. Connect to Tailscale first if your server needs it.
                </Text>
              </View>
              <View style={styles.field}>
                <Text style={[styles.label, { color: colors.text }]}>Auth token (optional)</Text>
                <TextInput
                  accessibilityLabel="Auth token (optional)"
                  value={draft.token}
                  onChangeText={(token) => setDraft({ ...draft, token })}
                  secureTextEntry
                  autoCapitalize="none"
                  autoCorrect={false}
                  autoComplete="off"
                  placeholder="Leave blank if not required"
                  placeholderTextColor={colors.muted}
                  style={[
                    styles.input,
                    { color: colors.text, backgroundColor: colors.surface, borderColor: colors.border },
                  ]}
                />
                <Text style={[styles.hint, { color: colors.muted }]}>The connection is saved on this device.</Text>
              </View>
              {tablet && (
                <View style={styles.toggle}>
                  <Text style={[styles.label, styles.root, { color: colors.text }]}>Use desktop layout</Text>
                  <Switch
                    accessibilityLabel="Use desktop layout"
                    style={styles.switch}
                    value={draft.desktop}
                    onValueChange={(desktop) => setDraft({ ...draft, desktop })}
                  />
                </View>
              )}
              {!!error && (
                <Text accessibilityRole="alert" style={[styles.body, { color: colors.error }]}>
                  {error}
                </Text>
              )}
              {button(
                saving ? "Connecting…" : "Connect",
                () => {
                  void connect();
                },
                true,
                saving || !draft.server.trim(),
              )}
              {!!draft.server &&
                button(
                  "Forget connection",
                  () => {
                    void forget();
                  },
                  false,
                  saving,
                )}
            </View>
          </ScrollView>
        </KeyboardAvoidingView>
      )}
    </SafeAreaView>
  );
}

const styles = StyleSheet.create({
  root: { flex: 1 },
  center: { flex: 1, alignSelf: "center" },
  setup: { flexGrow: 1, padding: 24, justifyContent: "center" },
  form: { width: "100%", maxWidth: 480, alignSelf: "center", gap: 16 },
  heading: { fontSize: 28, lineHeight: 36, fontWeight: "600" },
  body: { fontSize: 16, lineHeight: 24 },
  label: { fontSize: 16, fontWeight: "500" },
  hint: { fontSize: 14, lineHeight: 20 },
  field: { gap: 8, marginTop: 8 },
  input: { borderWidth: 1, borderRadius: 8, minHeight: 52, paddingHorizontal: 16, paddingVertical: 12, fontSize: 16 },
  button: {
    minHeight: 48,
    paddingHorizontal: 16,
    paddingVertical: 12,
    borderRadius: 8,
    borderWidth: 1,
    alignItems: "center",
    justifyContent: "center",
  },
  buttonText: { fontSize: 16, fontWeight: "600" },
  toggle: { flexDirection: "row", alignItems: "center", gap: 16, minHeight: 48 },
  switch: { minWidth: 48, minHeight: 48 },
  failure: {
    flex: 1,
    justifyContent: "center",
    padding: 24,
    gap: 16,
    maxWidth: 520,
    width: "100%",
    alignSelf: "center",
  },
});
