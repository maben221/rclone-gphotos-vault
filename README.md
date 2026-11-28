# rclone-gphotos-vault

An out-of-tree `rclone` backend for Google Photos based on [akhil-rana/rclone-gphotos-oot](https://github.com/akhil-rana/rclone-gphotos-oot), extended with transparent **MP4 Vault** support so you can store, mount, and open arbitrary non-media files (`.docx`, `.pdf`, `.pptx`, `.zip`, `.txt`, etc.) on Windows and Android.

## Key Features

- **Google Photos Mobile API Backend (`gphotosmobile`)**: Lists, uploads, downloads, and mounts your Google Photos library with local SQLite metadata caching and fast incremental delta syncs.
- **Transparent MP4 Vault (`vault_mode = true`)**:
  - Automatically wraps non-photo/non-video files into valid ISO/IEC 14496-12 MP4 containers (`<filename>.ghvault.mp4`) using a custom `uuid` box (`GOTOHPVAULT00001` / `GHV1`) with an embedded 6.8 KB H.264 carrier (`vault_carrier.mp4`).
  - **No FFmpeg required** on Windows.
  - Embeds original filename, MIME type, exact byte size, and **SHA-256** checksum inside the container and verifies every byte on read.
  - Strips `.ghvault.mp4` in directory listings (`rclone ls`, `rclone mount`, Windows File Explorer) so files appear with their real names, extensions, and unwrapped sizes.
  - **Cross-platform compatible** with Gotohp Vault for Android.
- **Native Windows Drive Mounting**: Built with `cmount` support for WinFsp so you can mount your Google Photos library and Vault files as a Windows drive letter (e.g., `G:\`).
- **Virtual Folder Modes**: Supports `flat`, `calendar`, `month`, `year`, and `description_path` (`{paths:["/dir"]}` captions for real nested folders).
- **Pixel XL Spoofing (`unlimited_upload = true`)**: Preserves original quality uploads without quota consumption on supported accounts.

## Windows Setup & Mounting

1. **Download `rclone-gphotos-vault.exe`** from the [Releases](../../releases) page.
2. **Install WinFsp** (required for `rclone mount` on Windows): [winfsp.dev/rel](https://winfsp.dev/rel/)
3. **Configure your remote**:
   ```powershell
   .\rclone-gphotos-vault.exe config
   ```
   - Create a new remote (for example, `gphotos`) and choose **`gphotosmobile`**.
   - For `auth_data`: choose `manual` (paste `oauth_token` from `https://accounts.google.com/EmbeddedSetup`) or paste your `androidId=...` credential string from `gotohp.config`.
   - Set `unlimited_upload` to `true` (recommended so Google Photos preserves the `uuid` box in Original Quality).
   - Set `list_mode` to `description_path` (for nested folders) or `flat`.
   - Leave `vault_mode` set to `true` (default).
4. **Mount as a Windows Drive**:
   ```powershell
   .\rclone-gphotos-vault.exe mount gphotos: G: --vfs-cache-mode full
   ```

## Common Commands

```powershell
# List files (Vault files appear with their real names)
.\rclone-gphotos-vault.exe ls gphotos:

# Copy a document or folder to Google Photos Vault
.\rclone-gphotos-vault.exe copy .\Documents gphotos:Documents --progress

# Restore files (automatically unwraps .ghvault.mp4 and verifies SHA-256)
.\rclone-gphotos-vault.exe copy gphotos:Documents .\Restored --progress
```

## Building from Source

Requires Go 1.24+.

```bash
# Run unit tests
CGO_ENABLED=0 go test -v ./backend/gphotosmobile/...

# Cross-compile Windows amd64 binary with WinFsp mount support
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go build -tags cmount -trimpath -ldflags="-s -w" -o rclone-gphotos-vault.exe .
```

## Important Notes

- Always use **Original Quality** (`unlimited_upload = true` or Storage Saver disabled). Storage Saver re-encodes videos and will strip custom `uuid` boxes.
- Do not rely on Google Photos as the sole backup for irreplaceable data.

## Acknowledgements

- [akhil-rana/rclone-gphotos-oot](https://github.com/akhil-rana/rclone-gphotos-oot) for the out-of-tree `gphotosmobile` backend, SQLite cache, and virtual folder implementation.
- [xob0t/gotohp](https://github.com/xob0t/gotohp) and [rclone/rclone](https://github.com/rclone/rclone).
