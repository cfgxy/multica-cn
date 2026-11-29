/**
 * Profile edit subscreen — name + avatar.
 *
 * Avatar tap opens a cross-platform ActionSheet (Take Photo / Choose from Library
 * / Remove). Uses useActionSheet() hook: iOS delegates to ActionSheetIOS native,
 * Android uses a Modal-based bottom sheet.
 *
 * Save runs PATCH /api/me then writes the returned user back to the auth
 * store via setUser — same source-of-truth pattern as web (server response
 * is authoritative, never the local form state).
 */
import { useEffect, useState } from "react";
import {
  Alert,
  ActivityIndicator,
  Pressable,
  ScrollView,
  View,
} from "react-native";
// RN 0.83 edge-to-edge 下 Android 的窗口 resize 失效，避让统一走
// keyboard-controller（behavior="padding" 两端一致），见 RUYI-30。
import { KeyboardAvoidingView } from "react-native-keyboard-controller";
import * as ImagePicker from "expo-image-picker";
import { Text } from "@/components/ui/text";
import { Button } from "@/components/ui/button";
import { TextField } from "@/components/ui/text-field";
import { Avatar, AvatarFallback, AvatarImage } from "@/components/ui/avatar";
import { resolveAttachmentUrl } from "@/lib/attachment-url";
import { Separator } from "@/components/ui/separator";
import { useActionSheet, ActionSheetModal } from "@/components/ui/action-sheet";
import { useAuthStore } from "@/data/auth-store";
import { api } from "@/data/api";
import { assetFromImagePicker } from "@/lib/picked-asset";
import i18n from "i18next";
import { useT } from "@/lib/use-t";

const MAX_AVATAR_BYTES = 5 * 1024 * 1024; // 5 MB — matches what's reasonable on cellular.

// RUYI-477: expo-image-picker ~55 在 iOS 上默认
// preferredAssetRepresentationMode=.current，选 HEIC（实况照片静态帧、
// 高效格式拍摄）时原样透出 HEIC 容器，渲染端无法解码。compatible 让
// PHPicker 直接给出 JPEG 兼容表示，从选择段根修。
const AVATAR_PICKER_OPTIONS = {
  mediaTypes: ["images"] as ["images"],
  allowsEditing: true,
  aspect: [1, 1] as [number, number],
  quality: 0.8,
  preferredAssetRepresentationMode:
    ImagePicker.UIImagePickerPreferredAssetRepresentationMode.Compatible,
};

function initialsOf(name: string | undefined): string {
  if (!name) return "?";
  return name
    .split(" ")
    .map((w) => w[0])
    .filter(Boolean)
    .slice(0, 2)
    .join("")
    .toUpperCase();
}

export default function ProfileSettingsScreen() {
  const user = useAuthStore((s) => s.user);
  const setUser = useAuthStore((s) => s.setUser);
  const sheet = useActionSheet();
  const { t } = useT("settings");

  const [name, setName] = useState(user?.name ?? "");
  const [saving, setSaving] = useState(false);
  const [uploading, setUploading] = useState(false);

  // Resync if `user` updates from outside (avatar upload, refetch, login as
  // different user). Without this the form would render stale init forever.
  useEffect(() => {
    setName(user?.name ?? "");
  }, [user]);

  const dirty = name.trim() !== (user?.name ?? "") && name.trim().length > 0;

  const handleAvatarPick = () => {
    // 相机/相册是 mobile 专属选项文案，web 资源无对应 key。
    // 这四条在数组里而非 JSX 内，覆盖率扫描器采不到（漏采清单第 3 类
    // 「外部定义的数组取值」），但它们是 ActionSheet 上实打实的可见文案，
    // 一并汉化——baseline 数字不会因此变化。
    const options = [
      t("mobile.avatar.take_photo", "Take Photo"),
      t("mobile.avatar.choose_from_library", "Choose from Library"),
      t("mobile.avatar.remove_photo", "Remove Photo"),
      t("mobile.avatar.cancel", "Cancel"),
    ];
    const removeIndex = user?.avatar_url ? 2 : -1;
    const cancelIndex = user?.avatar_url ? 3 : 2;
    const visibleOptions = user?.avatar_url ? options : options.filter((_, i) => i !== 2);

    sheet.show({
      options: visibleOptions,
      cancelButtonIndex: cancelIndex,
      destructiveButtonIndex: removeIndex >= 0 ? removeIndex : undefined,
      onSelect: async (index) => {
        if (index === cancelIndex) return;
        if (index === 0) await pickFromCamera();
        else if (index === 1) await pickFromLibrary();
        else if (index === removeIndex) await removeAvatar();
      },
    });
  };

  const pickFromCamera = async () => {
    const perm = await ImagePicker.requestCameraPermissionsAsync();
    if (!perm.granted) {
      Alert.alert(
        t("mobile.avatar.permission_title", "Permission needed"),
        t(
          "mobile.avatar.permission_camera",
          "Camera access is required to take a photo.",
        ),
      );
      return;
    }
    const result = await ImagePicker.launchCameraAsync(AVATAR_PICKER_OPTIONS);
    if (!result.canceled) await uploadAvatar(result.assets[0]);
  };

  const pickFromLibrary = async () => {
    const result = await ImagePicker.launchImageLibraryAsync(
      AVATAR_PICKER_OPTIONS,
    );
    if (!result.canceled) await uploadAvatar(result.assets[0]);
  };

  const uploadAvatar = async (asset: ImagePicker.ImagePickerAsset) => {
    if (asset.fileSize && asset.fileSize > MAX_AVATAR_BYTES) {
      Alert.alert(
        t("mobile.avatar.too_large_title", "Image too large"),
        t("mobile.avatar.too_large_body", "Pick an image under 5 MB."),
      );
      return;
    }
    const fileAsset = assetFromImagePicker(asset);

    setUploading(true);
    try {
      const attachment = await api.uploadFile(fileAsset);
      const updated = await api.updateMe({ avatar_url: attachment.url });
      setUser(updated);
    } catch (err) {
      Alert.alert(
        i18n.t("common:avatar_upload.failed", "Failed to upload avatar"),
        err instanceof Error
          ? err.message
          : t("mobile.avatar.upload_failed_body", "Could not upload avatar."),
      );
    } finally {
      setUploading(false);
    }
  };

  const removeAvatar = async () => {
    setUploading(true);
    try {
      const updated = await api.updateMe({ avatar_url: "" });
      setUser(updated);
    } catch (err) {
      Alert.alert(
        t("mobile.avatar.remove_failed_title", "Remove failed"),
        err instanceof Error
          ? err.message
          : t("mobile.avatar.remove_failed_body", "Could not remove avatar."),
      );
    } finally {
      setUploading(false);
    }
  };

  const handleSave = async () => {
    if (!dirty) return;
    setSaving(true);
    try {
      const updated = await api.updateMe({ name: name.trim() });
      setUser(updated);
    } catch (err) {
      Alert.alert(
        t("mobile.account.save_failed_title", "Save failed"),
        err instanceof Error ? err.message : t("account.toast_profile_failed", "Failed to update profile"),
      );
    } finally {
      setSaving(false);
    }
  };

  return (
    <KeyboardAvoidingView className="flex-1" behavior="padding">
      <ScrollView
        className="flex-1 bg-background"
        contentContainerClassName="px-4 py-6 gap-6"
        keyboardShouldPersistTaps="handled"
      >
        <View className="items-center gap-3">
          <Pressable onPress={handleAvatarPick} disabled={uploading}>
            <Avatar alt={user?.name ?? "Your avatar"} className="size-24">
              {user?.avatar_url ? (
                <AvatarImage
                  source={{
                    uri:
                      resolveAttachmentUrl(user.avatar_url) ?? user.avatar_url,
                  }}
                />
              ) : null}
              <AvatarFallback>
                <Text className="text-2xl font-semibold text-muted-foreground">
                  {initialsOf(user?.name)}
                </Text>
              </AvatarFallback>
            </Avatar>
          </Pressable>
          {uploading ? (
            <ActivityIndicator />
          ) : (
            <Text className="text-xs text-muted-foreground">
              {i18n.t("common:avatar_upload.change", "Change avatar")}
            </Text>
          )}
        </View>

        <Separator />

        <View className="gap-4">
          <View>
            <Text className="text-xs text-muted-foreground mb-1.5">{t("account.name_label", "Name")}</Text>
            <TextField
              value={name}
              onChangeText={setName}
              placeholder={t("mobile.account.name_placeholder", "Your name")}
              autoCapitalize="words"
              autoCorrect={false}
              returnKeyType="done"
            />
          </View>
          <View>
            <Text className="text-xs text-muted-foreground mb-1.5">{i18n.t("auth:common.email", "Email")}</Text>
            <View className="rounded-md border border-border bg-muted px-3 py-2.5">
              <Text className="text-base text-muted-foreground">
                {user?.email ?? "—"}
              </Text>
            </View>
            <Text className="text-xs text-muted-foreground mt-1.5">
              {t(
                "mobile.account.email_hint",
                "Email is set at sign-up and can't be changed here.",
              )}
            </Text>
          </View>
        </View>

        <Button onPress={handleSave} disabled={!dirty || saving}>
          <Text>{saving ? t("account.saving", "Updating...") : t("account.save", "Update Profile")}</Text>
        </Button>
        <ActionSheetModal {...sheet.modalProps} />
      </ScrollView>
    </KeyboardAvoidingView>
  );
}
