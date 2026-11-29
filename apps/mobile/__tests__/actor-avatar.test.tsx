import { act, fireEvent, render, screen } from "@testing-library/react-native";
import { Image } from "react-native";
import { useServerStore } from "@/data/server-store";

let mockAvatarUrl: string | null = null;
let mockActorName = "Agent One";

jest.mock("react-native-reanimated", () => {
  const { View } = require("react-native");
  return {
    __esModule: true,
    default: { View },
    View,
    useSharedValue: (initial: number) => ({ value: initial }),
    useAnimatedStyle: () => ({}),
    withRepeat: () => 0,
    withTiming: () => 0,
  };
});

jest.mock("nativewind", () => ({
  useColorScheme: () => ({ colorScheme: "light" }),
}));

jest.mock("@/data/use-actor-name", () => ({
  useActorLookup: () => ({
    getName: () => mockActorName,
    getAvatarUrl: () => mockAvatarUrl,
  }),
  getInitials: (name: string) =>
    name
      .split(" ")
      .map((w) => w[0])
      .join("")
      .slice(0, 2)
      .toUpperCase(),
}));

jest.mock("@/data/workspace-store", () => ({
  useWorkspaceStore: () => "workspace-1",
}));

jest.mock("@/lib/use-agent-presence", () => ({
  useAgentPresence: () => "offline",
}));

jest.mock("@/components/ui/text", () => {
  const { Text } = jest.requireActual<typeof import("react-native")>("react-native");
  return { Text };
});

import { ActorAvatar } from "@/components/ui/actor-avatar";

describe("ActorAvatar image rendering and fallback (RUYI-978)", () => {
  beforeEach(() => {
    useServerStore.setState({ hydrated: true });
    mockAvatarUrl = null;
    mockActorName = "Agent One";
  });

  it("renders Image with resolved absolute URL when avatarUrl is server-relative", async () => {
    await render(
      <ActorAvatar
        type="agent"
        id="agent-1"
        avatarUrl="/uploads/workspaces/ws1/custom-avatar.jpg"
        size={36}
      />,
    );

    const img = screen.getByLabelText("Agent One");
    expect(img).toBeTruthy();
    expect(img.props.source).toEqual({
      uri: "http://localhost:21801/uploads/workspaces/ws1/custom-avatar.jpg",
    });
  });

  it("renders Image with resolved absolute URL when looked up from directory (no avatarUrl prop)", async () => {
    mockAvatarUrl = "http://localhost:21801/uploads/workspaces/ws1/agent.png";
    await render(<ActorAvatar type="agent" id="agent-1" size={36} />);

    const img = screen.getByLabelText("Agent One");
    expect(img).toBeTruthy();
    expect(img.props.source).toEqual({
      uri: "http://localhost:21801/uploads/workspaces/ws1/agent.png",
    });
  });

  it("renders Image with already-absolute URL unchanged", async () => {
    await render(
      <ActorAvatar
        type="agent"
        id="agent-1"
        avatarUrl="https://cdn.example.com/agent.jpg"
        size={36}
      />,
    );

    const img = screen.getByLabelText("Agent One");
    expect(img.props.source).toEqual({
      uri: "https://cdn.example.com/agent.jpg",
    });
  });

  it("renders emoji text when avatarUrl starts with emoji:", async () => {
    await render(
      <ActorAvatar
        type="agent"
        id="agent-1"
        avatarUrl="emoji:🤖"
        size={36}
      />,
    );

    expect(screen.getByText("🤖")).toBeTruthy();
    expect(screen.queryByText("AO")).toBeNull();
  });

  it("renders initials fallback when avatarUrl is null/missing", async () => {
    await render(<ActorAvatar type="agent" id="agent-1" size={36} />);

    expect(screen.getByText("AO")).toBeTruthy();
  });

  it("falls back to initials when Image encounters an error", async () => {
    await render(
      <ActorAvatar
        type="agent"
        id="agent-1"
        avatarUrl="/uploads/broken.jpg"
        size={36}
      />,
    );

    const img = screen.getByLabelText("Agent One");
    await act(async () => {
      img.props.onError();
    });

    expect(screen.getByText("AO")).toBeTruthy();
  });

  it("renders squad image when squad has avatar_url", async () => {
    mockActorName = "Core Squad";
    await render(
      <ActorAvatar
        type="squad"
        id="squad-1"
        avatarUrl="/uploads/squads/squad-1.png"
        size={40}
      />,
    );

    const img = screen.getByLabelText("Core Squad");
    expect(img).toBeTruthy();
    expect(img.props.source).toEqual({
      uri: "http://localhost:21801/uploads/squads/squad-1.png",
    });
    // Soft square radius: Math.round(40 * 0.22) = 9
    expect(img.props.style.borderRadius).toBe(9);
  });
});
