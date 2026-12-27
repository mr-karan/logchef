import { describe, expect, it } from "vitest";
import { createApp, h, nextTick, reactive } from "vue";
import { i18n } from "@/i18n";
import AlertScheduleSection from "../AlertScheduleSection.vue";
import type { AlertFormState } from "@/composables/useAlertForm";

describe("AlertScheduleSection", () => {
  it("shows the threshold error next to the field and ties it to the input", async () => {
    const form = reactive({
      lookback_seconds: 300, threshold_operator: "gt", threshold_value: 1, frequency_seconds: 60,
      no_data_policy: "zero", notify_on_resolve: true,
    }) as AlertFormState;
    const props = reactive<{ thresholdError: string | null }>({ thresholdError: null });
    const host = document.createElement("div");
    const app = createApp({ render: () => h(AlertScheduleSection, { form, disabled: false, ...props }) });
    app.use(i18n).mount(host);
    const input = host.querySelector<HTMLInputElement>("#alert-threshold-value")!;
    expect(input.getAttribute("aria-invalid")).toBe("false");

    input.value = "";
    input.dispatchEvent(new Event("input"));
    props.thresholdError = "Enter a threshold value.";
    await nextTick();

    expect(form.threshold_value).toBe("");
    expect(input.getAttribute("aria-invalid")).toBe("true");
    expect(host.querySelector(`#${input.getAttribute("aria-describedby")}`)?.textContent).toBe("Enter a threshold value.");
    app.unmount();
  });
});
