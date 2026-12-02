# yijie Web 管理端 · 苹果风格毛玻璃界面设计方案 v0.1

> 适用范围：`web/`（React 18 + Vite）管理端界面。定位不变：Web 只做管理与配置，播放走客户端。
> 设计基线：Apple HIG 视觉语言（iOS 17 / macOS Sonoma 观感）+ WCAG 2.2 AA。

---

## 1. 设计目标与原则

| 原则 | 说明 |
|---|---|
| 内容优先 | 毛玻璃只用于"容器层"（导航、卡片、顶栏），正文区域保持高对比、不堆叠特效 |
| 移动优先 | 从 320px 起步设计，先保证手机可用，再向桌面增强 |
| 克制动效 | 只动画 `transform` / `opacity`，时长 0.2–0.3s，缓动 `cubic-bezier(0.25, 0.1, 0.25, 1)` |
| 无障碍兜底 | 所有毛玻璃容器内文字对比度 ≥ 4.5:1；提供 `@supports not (backdrop-filter: blur(1px))` 降级为实色 |

---

## 2. 移动优先布局

### 2.1 断点（渐进增强）

| 断点 | 宽度 | 布局形态 |
|---|---|---|
| Base | ≥ 320px | 单列，**底部 Tab 栏**导航（8 项收敛为 5 个 Tab + "更多"页） |
| ≥ 768px | 平板 | 单列内容区加宽，底部 Tab 保留；卡片改双列网格 |
| ≥ 992px | 笔记本 | **左侧毛玻璃侧边栏 240px**，底部 Tab 隐藏 |
| ≥ 1200px | 桌面 | 侧边栏 260px + 内容区最大宽 1120px 居中 |

### 2.2 导航收敛（8 项 → 5 Tab + 更多）

- 移动端底部 Tab：`仪表盘` · `媒体库` · `整理` · `播放` · `更多`
- `更多` 页收纳：网盘与 strm、插件、用户与设备、系统设置、退出登录
- ≥ 992px 恢复为左侧栏完整 8 项（与现有信息架构一致，不改变路由）

### 2.3 结构骨架

```
移动端                          桌面 (≥992px)
┌──────────────────┐          ┌────────┬──────────────────┐
│ 大标题 Large Title│          │ 毛玻璃  │  毛玻璃顶栏(吸顶) │
│ (滚动后收缩为顶栏) │          │ 侧边栏  ├──────────────────┤
│ 毛玻璃吸顶顶栏     │          │ 240px  │  内容卡片流        │
│ 内容卡片流        │          │        │  (max-w 1120px)   │
│ ── 毛玻璃底部Tab ──│          └────────┴──────────────────┘
└──────────────────┘
```

- 顶栏 / 底部 Tab：`position: sticky/fixed` + `backdrop-filter: blur(20px) saturate(180%)`
- 侧边栏（桌面）：`blur(40px)`，导航项选中态用半透明主色胶囊
- 页面背景铺设 2–3 个大尺寸柔和色斑（蓝色/紫色 radial-gradient），让毛玻璃"有东西可糊"

---

## 3. 配色方案（Light 默认，Dark 为二期）

### 3.1 品牌主色：iOS 系统蓝

| Token | 色值 | 用途 |
|---|---|---|
| `--primary` | `#007AFF` | 主按钮、选中态、链接、焦点环 |
| `--primary-hover` | `#0066D6` | 桌面 hover |
| `--primary-press` | `#004C99` | 按压态 |
| `--primary-soft` | `rgba(0,122,255,0.12)` | 选中胶囊、浅底强调 |

### 3.2 中性色（玻璃层与文字）

| Token | 色值 | 用途 |
|---|---|---|
| `--bg-base` | `#F2F3F7` | 页面底色（偏冷灰，衬托玻璃） |
| `--glass-fill` | `rgba(255,255,255,0.65)` | 玻璃卡片基底（配 blur 20px） |
| `--glass-fill-thin` | `rgba(255,255,255,0.45)` | 顶栏/Tab 栏 |
| `--glass-border` | `rgba(255,255,255,0.55)` | 玻璃描边（内侧高光感） |
| `--glass-hairline` | `rgba(60,60,67,0.12)` | 分隔线（iOS hairline） |
| `--text` | `#1D1D1F` | 主文字（Apple 官网同款近黑） |
| `--text-secondary` | `#6E6E73` | 次要文字 |
| `--text-tertiary` | `#86868B` | 占位符、禁用 |

### 3.3 语义色（iOS 系统色）

| Token | 色值 | 用途 |
|---|---|---|
| `--ok` | `#34C759` | 成功 / 健康状态 |
| `--warn` | `#FF9500` | 警告（整理冲突、待处理） |
| `--danger` | `#FF3B30` | 错误 / 删除操作 |
| `--tag-ok-bg` | `rgba(52,199,89,0.12)` | 标签浅底 |
| `--tag-warn-bg` | `rgba(255,149,0,0.12)` | 标签浅底 |
| `--tag-err-bg` | `rgba(255,59,48,0.12)` | 标签浅底 |

> 语义色一律"色值 + 图标/文字"双通道表达，不单靠颜色（WCAG 1.4.1）。
> 玻璃卡片上语义文字必须用实色语义色（如 `#FF3B30` 在白玻璃上对比度 4.0+，配 13px Semibold 以上），禁止半透明文字。

### 3.4 圆角体系（Apple 连续曲率感）

| Token | 值 | 用途 |
|---|---|---|
| `--radius-sm` | 8px | 标签、输入框内嵌元素 |
| `--radius-md` | 12px | 按钮、输入框 |
| `--radius-lg` | 16px | 玻璃卡片 |
| `--radius-xl` | 20px | 弹窗、抽屉 |
| Tab 选中胶囊 | 9999px | 全圆胶囊 |

---

## 4. 字体方案

### 4.1 字体栈（零外部依赖，直接用系统字体）

```css
font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text",
  "PingFang SC", "Hiragino Sans GB", "Microsoft YaHei",
  "Segoe UI", Roboto, sans-serif;

/* 数字/日志等宽场景 */
font-family: ui-monospace, "SF Mono", SFMono-Regular, Menlo, Consolas, monospace;
```

- 中文以苹方（macOS/iOS）/ 雅黑（Windows）回退，与现有栈兼容，**无需引入字体文件**
- 限制两种字体搭配：界面用系统 Sans，日志/路径用等宽

### 4.2 字号刻度（8px 基线，最多 7 档）

| Token | 字号/行高 | 字重 | 用途 |
|---|---|---|---|
| `--text-xs` | 12px / 16px | 400 | 标签、辅助说明、表格次要列 |
| `--text-sm` | 13px / 18px | 400 | 正文次要、表格 |
| `--text-base` | 15px / 22px | 400 | 正文（移动端基准，桌面 14px） |
| `--text-title` | 17px / 24px | 600 | 卡片标题、导航项 |
| `--text-large-title` | 28px / 34px | 700 | 页面 Large Title（iOS 风格大标题） |
| `--text-stat` | 32px / 36px | 700 | 仪表盘统计数字（SF 数字圆润感，`font-variant-numeric: tabular-nums`） |
| `--text-hero` | 48px / 52px | 700 | 空态/引导页大字（备 用） |

### 4.3 字重与间距

- 字重只用三档：400（正文）/ 600（Semibold 强调）/ 700（大标题、数字）
- 中文字距默认 0；英文数字块可用 `letter-spacing: -0.02em` 增加紧凑感
- 间距一律 8px 倍数：卡片内边距 16px，卡片间距 12px（移动）/ 16px（桌面）

---

## 5. 毛玻璃（Glassmorphism）实现规范

### 5.1 核心配方

```css
.glass {
  background: var(--glass-fill);          /* rgba(255,255,255,0.65) */
  backdrop-filter: blur(20px) saturate(180%);
  -webkit-backdrop-filter: blur(20px) saturate(180%);
  border: 1px solid var(--glass-border);  /* 白色半透明描边，模拟玻璃棱边 */
  box-shadow: 0 1px 3px rgba(0,0,0,0.06), 0 8px 24px rgba(0,0,0,0.06);
  border-radius: var(--radius-lg);
}

.glass-thin {  /* 顶栏 / 底部Tab */
  background: var(--glass-fill-thin);
  backdrop-filter: blur(20px) saturate(180%);
}

.glass-sidebar {  /* 桌面侧边栏 */
  background: rgba(255,255,255,0.55);
  backdrop-filter: blur(40px) saturate(180%);
}
```

### 5.2 背景层（让模糊有内容）

```css
body::before {
  content: "";
  position: fixed;
  inset: 0;
  z-index: -1;
  background:
    radial-gradient(600px 600px at 15% 10%, rgba(0,122,255,0.14), transparent 70%),
    radial-gradient(500px 500px at 85% 25%, rgba(175,82,222,0.12), transparent 70%),
    radial-gradient(700px 500px at 50% 95%, rgba(90,200,250,0.10), transparent 70%),
    var(--bg-base);
}
```

### 5.3 性能与降级（管理端跑在 NAS 用户的各种设备上，必须做）

1. **降级**：`@supports not (backdrop-filter: blur(1px))` 时把玻璃层换成实色 `rgba(255,255,255,0.92)`，视觉几乎无损
2. **GPU 限制**：同屏玻璃层 ≤ 6 个；表格行、列表项**不做**逐行毛玻璃，只有卡片容器做
3. **低端设备**：`@media (prefers-reduced-transparency: reduce)` 关闭 blur 改实色
4. **滚动性能**：玻璃层固定在 sticky/fixed，模糊区域不随内容重排
5. **Firefox**：旧版需 `-webkit-` 前缀 + 降级兜底，`backdrop-filter` 已支持 103+

---

## 6. 组件清单与状态

| 组件 | 苹果风格要点 |
|---|---|
| 底部 Tab 栏 | 5 Tab，毛玻璃薄底，图标 + 12px 文字，选中变主色 |
| 侧边栏 | 毛玻璃厚底，选中项为主色 12% 透明胶囊 + 白字 |
| 玻璃卡片 | 16px 圆角、白玻璃、悬浮阴影；按下 `scale(0.98)` |
| 按钮 | 主按钮 `#007AFF` 实色 12px 圆角；次按钮 `rgba(0,122,255,0.12)` 浅底；危险 `#FF3B30` |
| 输入框 | 玻璃底 `rgba(255,255,255,0.5)`，聚焦时描边 `#007AFF` + 4px 主色 20% 光晕 |
| 表格 | 移动端改卡片列表（每行一卡）；桌面玻璃表头 + hairline 分隔 |
| 状态标签 | 语义色浅底胶囊（如 `rgba(52,199,89,0.12)` 底 + `#248A3D` 文字） |
| 弹窗 | 居中 `radius-xl` 玻璃卡 + 遮罩 `rgba(0,0,0,0.35)` + `blur(8px)` |
| Toast | 顶部下滑玻璃胶囊，成功/错误左侧语义色圆点 |
| 步骤条（向导） | iOS 分段控件样式：全圆胶囊，选中实色主色 |
| 日志框 | 保持深色 `#1D1D1F` 底（等宽字体场景不玻璃化，保证可读性） |
| 空态 | 居中 SF Symbols 风格线性图标 + 次要文字 |

### 状态矩阵（所有交互组件必须有）

`默认` / `hover`(桌面) / `按压 scale(0.96–0.98)` / `聚焦(2px 主色环, offset 2px)` / `加载(骨架屏 shimmer)` / `成功` / `错误` / `禁用(40% 透明)` / `空态`

---

## 7. 微交互参数

| 交互 | 参数 |
|---|---|
| 按钮悬停（桌面） | `scale(1.03)`，0.2s |
| 按钮按压 | `scale(0.96)`，0.15s |
| 卡片按压 | `scale(0.98)`，0.2s |
| 页面切换 | 内容区淡入 + 上移 8px，0.25s ease-out |
| Tab 切换 | 选中胶囊 `transform` 平移过渡，0.25s |
| Large Title 收缩 | 滚动监听，标题从 28px 缩至 17px 吸顶，0.3s |
| 弹窗出入 | `opacity` + `scale(0.96→1)`，0.25s |
| 骨架屏 | 渐变 shimmer 1.2s 循环（仅 opacity/transform） |

> 全部遵守 `prefers-reduced-motion: reduce` 时禁用动效。

---

## 8. 无障碍检查清单（WCAG 2.2 AA）

- [ ] 玻璃层上正文对比度 ≥ 4.5:1；大字号(≥18.66px bold) ≥ 3:1
- [ ] 语义信息不只靠颜色（状态标签带文字/图标）
- [ ] 键盘可达：Tab 顺序符合视觉顺序；底部 Tab / 侧边栏均可键盘操作
- [ ] 焦点环在毛玻璃上可见：`outline: 2px solid #007AFF; outline-offset: 2px`
- [ ] 触控目标 ≥ 44×44px（底部 Tab、按钮、表格行按钮）
- [ ] ARIA：侧边栏 `aria-label="主导航"`（已有）；选中项 `aria-current="page"`；弹窗 `role="dialog"` + 焦点圈定
- [ ] 动效尊重 `prefers-reduced-motion`；玻璃尊重 `prefers-reduced-transparency`
- [ ] 标题层级：每页一个 `h1`（Large Title），卡片标题 `h2`

---

## 9. 落地路径（对现有 `web/src` 的改造）

1. **第一阶段（纯 CSS，改 `styles.css`）**：替换设计 token（3/4 节全部变量）、玻璃配方（5 节）、body 背景层；现有 class 名不变，改动即可生效
2. **第二阶段（App.tsx 布局）**：≥992px 侧边栏玻璃化；<992px 增加底部 Tab + "更多"页；导航项加 `aria-current`
3. **第三阶段（组件打磨）**：Large Title 吸顶、按钮/输入框状态、骨架屏、Toast 玻璃化
4. **验证**：320px / 375px / 768px / 1280px 四档截图核对；`@supports` 降级在 Firefox ESR 验证

> 风险提示：`backdrop-filter` 在大量列表页（媒体库数百行）注意只对容器卡片使用；Safari 上玻璃层嵌套（玻璃卡片里再套玻璃）会出现模糊叠加发灰，禁止嵌套玻璃层。
