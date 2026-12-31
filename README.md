# Codex Image

在 Codex 里用中文生图、改图，或从参考图反推提示词。支持使用已登录的 Codex 账号，也可配置 API 服务指定模型、批量出图和生成视频。

**[下载最新正式版](https://github.com/IGreyeyes/codex-image/releases/latest)** · [使用指南](docs/使用指南.md) · [常见问题](docs/使用指南.md#常见问题) · [更新日志](https://github.com/IGreyeyes/codex-image/releases)

## 快速开始

1. 从最新正式版下载带版本号的安装包（本版为 `codex-image-v1.2.1.zip`）并完整解压。Windows 双击 `install.cmd`，macOS 在解压目录运行 `sh install.command`。
2. 选择 **Codex 账号**，点 **检测账号连接** 和 **保存账号模式**，无需密钥。也可选 **API 服务**，填写自己的服务地址及密钥，检测后保存。切换后重新打开面板。
3. 打开 Codex 新对话，发送下面这句话。

```text
使用 $codex-image 打开生图面板，预填提示词「剪纸风格，一只白色纸船漂过紫色山峦间的湖面」。
```

在面板中选好画幅和画质后，点击 **开始生成**。账号模式由 Codex 自动选择模型，可预览型号、尺寸和画质偏好，生成后可核对原图尺寸与比例。API 服务可以指定型号。

想从已有图片提取提示词，切换到 **图片反推**，粘贴图片后点击 **开始反推**。API 模式默认流式接收，面板会显示进度。结果可以单独使用，也可以连同原图一起带回生成面板。

<details>
<summary>查看生图与反推界面</summary>

![生图面板，选择模型、画幅和画质](docs/panel.png)

![图片反推，查看完整提示词和详细分析](docs/reverse.png)

</details>

**已安装用户**可在面板左上角点击 **检查更新**，或直接对 Codex 说「更新一下 codex-image」。[旧版手动升级](docs/使用指南.md#已安装用户更新)

社区维护的 Codex 技能。账号模式使用 Codex 额度，独立面板需本机 Codex 支持账号登录。API 模式由服务商计费。[隐私与费用](docs/使用指南.md#隐私与费用) · [来源与许可](docs/使用指南.md#来源与许可说明) · [发布流程](docs/发布流程.md)
