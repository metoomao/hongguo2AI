from PIL import Image, ImageDraw, ImageFilter

S = 512
img = Image.new('RGBA', (S, S), (0, 0, 0, 0))

# 苹果主体：椭圆 + 左右两个顶部圆瓣，中间挖出凹槽
mask = Image.new('L', (S, S), 0)
d = ImageDraw.Draw(mask)
d.ellipse((90, 155, 422, 470), fill=255)
d.ellipse((108, 120, 300, 310), fill=255)
d.ellipse((212, 120, 404, 310), fill=255)
d.ellipse((228, 112, 284, 205), fill=0)

# 深红硬描边（贴纸风）
outline = mask.filter(ImageFilter.MaxFilter(25))
edge = Image.new('RGBA', (S, S), (120, 24, 28, 255))
edge.putalpha(outline)
img.alpha_composite(edge)

# 亮红果身
body = Image.new('RGBA', (S, S), (255, 74, 61, 255))
body.putalpha(mask)
img.alpha_composite(body)

d = ImageDraw.Draw(img)
# 底部暗红弧，增加一点立体感
d.arc((100, 160, 412, 465), 18, 162, fill=(190, 38, 38, 110), width=18)

# 果梗
d.line((256, 152, 262, 82), fill=(96, 56, 32, 255), width=18)
d.ellipse((250, 76, 274, 96), fill=(96, 56, 32, 255))

# 叶子
d.ellipse((262, 82, 372, 140), fill=(76, 176, 80, 255), outline=(32, 110, 48, 255), width=6)
d.line((276, 128, 356, 98), fill=(32, 110, 48, 255), width=5)

# 高光
d.ellipse((150, 195, 205, 250), fill=(255, 255, 255, 170))
d.ellipse((118, 255, 142, 290), fill=(255, 255, 255, 110))

img = img.resize((256, 256), Image.LANCZOS)
out = 'C:/Users/14552/Desktop/红果PC/app/app_icon.ico'
img.save(out, sizes=[(16, 16), (32, 32), (48, 48), (64, 64), (128, 128), (256, 256)])
img.save('C:/Users/14552/Desktop/红果PC/screenshots/app-icon-preview.png')
print('saved', out)
