# Using Windows (WSL2)

On Windows, egzo is the Linux binary running inside a WSL2 distro.

| engine | status |
|---|---|
| Docker Engine installed in the distro | experimental: tried by hand and works as on Linux; the specs have not run there |
| Docker Desktop with its WSL integration | not tested ([#147](https://github.com/egzo-ai/egzo/issues/147)) |

Tried with egzo 0.23.0 on Windows 11, Ubuntu 26.04.1, Docker 29.1.3 (Ubuntu's `docker.io` package) and the WSL kernel
6.18.64.2-microsoft-standard-WSL2.

## Set it up

1. In PowerShell, install the distro, then open it:

   ```console
   > wsl --install -d Ubuntu-26.04
   ```

2. In the distro, install Docker, and let your user reach it:

   ```console
   $ sudo apt update && sudo apt install docker.io
   $ sudo usermod -aG docker $USER
   ```

   Run `wsl --shutdown` in PowerShell and open the distro again, for the group to apply. egzo needs
   [Docker 28 or later](install.md#check-the-setup).

3. Follow [the quick start](quick-start.md) in the distro. Open the hub at `http://localhost:8080` in a Windows browser: WSL forwards
   `localhost` to the distro.

## What to know

- **Keep the project in the distro's filesystem**, such as `~/src/myapp`, not under `/mnt/c`: Windows drives are slower there and have
  different file permissions.
- **WSL stops a distro that is idle**, and Docker running in it [does not keep it
  alive](https://learn.microsoft.com/windows/wsl/systemd). Your agents stop with it. Keep a terminal open in the distro, or turn the
  idle shutdown off in `%UserProfile%\.wslconfig` ([Microsoft's reference](https://learn.microsoft.com/windows/wsl/wsl-config)), then
  run `wsl --shutdown` once:

  ```ini
  [general]
  instanceIdleTimeout=-1
  ```

