# Codex Image

在 Codex 里用中文生图、改图，或从参考图反推提示词。也支持批量出图和文生视频。

**[下载最新版](https://github.com/IGreyeyes/codex-image/releases/latest)** · [使用指南](docs/使用指南.md) · [常见问题](docs/使用指南.md#常见问题) · [更新日志](https://github.com/IGreyeyes/codex-image/releases)

## 快速开始

1. 下载 `codex-image-vX.Y.Z.zip` 并完整解压。Windows 双击 `install.cmd`，macOS 在解压目录运行 `sh install.command`。
2. 在本机配置页填写图片服务的 API 地址和密钥，点击 **检测连接**，再点 **保存配置**。密钥请勿发到聊天中。
3. 打开 Codex 新对话，发送下面这句话。

```text
使用 $codex-image 打开生图面板，预填提示词「剪纸风格，一只白色纸船漂过紫色山峦间的湖面」。
```

在面板中选好模型、画幅和画质后，点击 **开始生成**。想从已有图片提取提示词，切换到 **图片反推**，粘贴图片后点击 **开始反推**。

<details>
<summary>查看生图与反推界面</summary>

![生图面板，选择模型、画幅和画质](docs/panel.png)

![图片反推，查看完整提示词和详细分析](docs/reverse.png)

</details>

**已安装用户**可在面板左上角点击 **检查更新**，或直接对 Codex 说「更新一下 codex-image」。[旧版手动升级](docs/使用指南.md#已安装用户更新)

社区维护的 Codex 技能，需自备 API 服务，生成和反推可能计费。[隐私与费用](docs/使用指南.md#隐私与费用) · [来源与许可](docs/使用指南.md#来源与许可说明) · [发布流程](docs/发布流程.md)
