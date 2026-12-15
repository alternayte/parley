import { useEffect, useState } from "react";
import { call, getAccount, getSession, getSetupStatus, signOut, type AccountOutBody } from "./api";
import { t } from "./copy";
import { AccountPage } from "./pages/Account";
import { AppPage } from "./pages/AppPage";
import { AppsPage } from "./pages/Apps";
import { DevicePage } from "./pages/Device";
import { InstancePage } from "./pages/Instance";
import { ResetPasswordPage } from "./pages/ResetPassword";
import { SetupPage } from "./pages/Setup";
import { SignInPage } from "./pages/SignIn";
import { TokensPage } from "./pages/Tokens";
import { Palette } from "./Palette";
import { navigate, useLocation } from "./router";
import { ErrorText, Link } from "./ui";

export function App() {
  const url = useLocation();
  const [account, setAccount] = useState<AccountOutBody | null | undefined>(undefined);
  const [needsSetup, setNeedsSetup] = useState(false);
  const [error, setError] = useState<unknown>(null);

  const load = async () => {
    setError(null);
    try {
      const setup = await call(getSetupStatus());
      setNeedsSetup(setup.needs_setup);
      const session = await getSession();
      if (!session.response?.ok || !session.data?.user) {
        setAccount(null);
        return;
      }
      setAccount(await call(getAccount()));
    } catch (err) {
      setError(err);
    }
  };
  useEffect(() => {
    void load();
  }, []);

  if (url.pathname === "/setup") return <SetupPage token={url.searchParams.get("token") ?? ""} needsSetup={needsSetup} onDone={load} />;
  if (url.pathname === "/reset-password") return <ResetPasswordPage token={url.searchParams.get("token") ?? ""} onDone={load} />;
  if (error) return <ErrorText error={error} />;
  if (account === undefined) return <p className="center">{t("common.loading")}</p>;
  if (account === null) return <SignInPage onSignedIn={load} />;

  const parts = url.pathname.split("/").filter(Boolean);
  let page;
  if (parts[0] === "apps" && parts[1]) page = <AppPage id={parts[1]} account={account} section={parts[2]} sub={parts[3]} />;
  else if (parts[0] === "account") page = <AccountPage />;
  else if (parts[0] === "tokens") page = <TokensPage account={account} />;
  else if (parts[0] === "instance" && account.instance_admin) page = <InstancePage />;
  else if (parts[0] === "device") page = <DevicePage code={url.searchParams.get("code") ?? ""} account={account} />;
  else page = <AppsPage account={account} onChange={load} />;

  return (
    <div className="shell">
      <header className="top">
        <strong>{t("app.title")}</strong>
        <nav>
          <Link to="/">{t("nav.apps")}</Link>
          <Link to="/tokens">{t("nav.tokens")}</Link>
          {account.instance_admin && <Link to="/instance">{t("nav.instance")}</Link>}
          <Link to="/account">{t("nav.account")}</Link>
        </nav>
        <Palette account={account} />
        <span className="who">{account.email}</span>
        <button
          type="button"
          onClick={async () => {
            await signOut();
            setAccount(null);
            navigate("/");
          }}
        >
          {t("nav.signOut")}
        </button>
      </header>
      <main tabIndex={-1}>{page}</main>
    </div>
  );
}
