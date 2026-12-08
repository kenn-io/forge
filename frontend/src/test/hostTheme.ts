export function setHostedDarkKenn(): () => void {
  const root = document.documentElement;
  const attributes = ["class", "data-kit-theme", "data-host-theme", "style"] as const;
  const previous = attributes.map((name) => root.getAttribute(name));
  // kit-ui-check-ignore: browser fixture selects a host theme for computed colors
  root.classList.add("dark");
  root.setAttribute("data-kit-theme", "kenn");
  root.setAttribute("data-host-theme", "");
  root.style.setProperty("--bg-primary", "#0c0d10");
  root.style.setProperty("--bg-surface", "#14151a");
  return () => {
    attributes.forEach((name, index) => {
      const value = previous[index];
      if (value == null) root.removeAttribute(name);
      else root.setAttribute(name, value);
    });
  };
}
