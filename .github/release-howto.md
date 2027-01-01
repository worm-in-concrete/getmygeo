### Quick Install (OpenWrt)

Download **both** packages for your OpenWrt branch and router architecture (`getmygeo` + architecture-independent `luci-app-getmygeo` for the LuCI web UI):

- **OpenWrt 24.10 (`opkg`):**
  ```sh
  opkg install ./getmygeo_*.ipk ./luci-app-getmygeo_*.ipk
  ```
- **OpenWrt 25.12 (`apk`):**
  ```sh
  apk add --allow-untrusted ./getmygeo-*.apk ./luci-app-getmygeo-*.apk
  ```

Verify the config and start or restart the service (always run `service getmygeo restart` after an install/upgrade):

```sh
getmygeo check
/etc/init.d/getmygeo enable
service getmygeo restart
/etc/init.d/rpcd reload
```

> After installing or upgrading, restart `getmygeo` (`service getmygeo restart`) so the running daemon picks up the new binary, reload `rpcd`, and hard-refresh the browser if the LuCI page looks cached. Verify downloads against `SHA256SUMS` / `SHA256SUMS-cli`.
>
> **Standalone CLI (`getmygeo-cli-*`):** download the binary for your OS/arch, `chmod +x`, and run `getmygeo-cli --help`.
>
> Full guide: [EN](https://github.com/worm-in-concrete/getmygeo/blob/main/docs/en/install.md) · [RU](https://github.com/worm-in-concrete/getmygeo/blob/main/docs/ru/install.md)
