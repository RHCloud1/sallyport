package cc.rhcloud.sallyport;

import android.Manifest;
import android.app.Activity;
import android.app.AlertDialog;
import android.content.ClipData;
import android.content.ClipboardManager;
import android.content.Context;
import android.content.Intent;
import android.content.SharedPreferences;
import android.content.pm.PackageManager;
import android.graphics.drawable.GradientDrawable;
import android.net.Uri;
import android.net.VpnService;
import android.os.Build;
import android.os.Bundle;
import android.widget.Button;
import android.widget.RadioGroup;
import android.widget.TextView;
import android.widget.Toast;

/** One screen: the on/off button, rule/global, the Brutal rate, and importing a link. */
public class MainActivity extends Activity implements SallyportVpn.Listener {
    private static final int REQ_VPN = 1;

    private SharedPreferences prefs;
    private TextView server, status, modeHint;
    private Button toggle, brutal;
    private RadioGroup mode;

    @Override
    protected void onCreate(Bundle state) {
        super.onCreate(state);
        setContentView(R.layout.main);
        prefs = Prefs.get(this);
        server = findViewById(R.id.server);
        status = findViewById(R.id.status);
        modeHint = findViewById(R.id.mode_hint);
        toggle = findViewById(R.id.toggle);
        mode = findViewById(R.id.mode);
        brutal = findViewById(R.id.brutal);

        mode.check(Prefs.mode(prefs).equals(Prefs.MODE_GLOBAL) ? R.id.mode_global : R.id.mode_rule);
        mode.setOnCheckedChangeListener((g, id) -> {
            String m = id == R.id.mode_global ? Prefs.MODE_GLOBAL : Prefs.MODE_RULE;
            prefs.edit().putString(Prefs.KEY_MODE, m).apply();
            if (SallyportVpn.state != SallyportVpn.IDLE) {
                startService(new Intent(this, SallyportVpn.class).setAction(SallyportVpn.ACTION_MODE));
            }
            render();
        });
        toggle.setOnClickListener(v -> {
            if (SallyportVpn.state == SallyportVpn.IDLE) {
                connect();
            } else {
                startService(new Intent(this, SallyportVpn.class).setAction(SallyportVpn.ACTION_STOP));
            }
        });
        brutal.setOnClickListener(v -> chooseBrutal());
        findViewById(R.id.import_link).setOnClickListener(v -> importLink());
    }

    @Override
    protected void onResume() {
        super.onResume();
        SallyportVpn.listeners.add(this);
        render();
    }

    @Override
    protected void onPause() {
        SallyportVpn.listeners.remove(this);
        super.onPause();
    }

    @Override
    public void onStateChanged() {
        runOnUiThread(this::render);
    }

    private void connect() {
        if (Prefs.link(prefs).isEmpty()) {
            Toast.makeText(this, R.string.need_link, Toast.LENGTH_LONG).show();
            return;
        }
        if (Build.VERSION.SDK_INT >= 33
                && checkSelfPermission(Manifest.permission.POST_NOTIFICATIONS) != PackageManager.PERMISSION_GRANTED
                && !prefs.getBoolean("asked_notify", false)) {
            prefs.edit().putBoolean("asked_notify", true).apply();
            requestPermissions(new String[] {Manifest.permission.POST_NOTIFICATIONS}, 0);
        }
        Intent consent = VpnService.prepare(this);
        if (consent != null) {
            startActivityForResult(consent, REQ_VPN);
        } else {
            onActivityResult(REQ_VPN, RESULT_OK, null);
        }
    }

    @Override
    protected void onActivityResult(int req, int result, Intent data) {
        if (req != REQ_VPN) return;
        if (result != RESULT_OK) {
            Toast.makeText(this, R.string.vpn_denied, Toast.LENGTH_SHORT).show();
            return;
        }
        Intent i = new Intent(this, SallyportVpn.class).setAction(SallyportVpn.ACTION_START);
        if (Build.VERSION.SDK_INT >= 26) startForegroundService(i);
        else startService(i);
    }

    private String brutalName(int mbps) {
        return mbps == 0 ? getString(R.string.brutal_off) : mbps + " Mbps";
    }

    private void chooseBrutal() {
        int[] rates = Prefs.BRUTAL_RATES;
        String[] names = new String[rates.length];
        int checked = 0;
        for (int i = 0; i < rates.length; i++) {
            names[i] = brutalName(rates[i]);
            if (rates[i] == Prefs.brutal(prefs)) checked = i;
        }
        new AlertDialog.Builder(this)
                .setTitle(R.string.brutal_title)
                .setSingleChoiceItems(names, checked, (d, which) -> {
                    d.dismiss();
                    if (rates[which] == Prefs.brutal(prefs)) return;
                    prefs.edit().putInt(Prefs.KEY_BRUTAL, rates[which]).apply();
                    // The rate is asked for when a tunnel opens: reconnect.
                    if (SallyportVpn.state != SallyportVpn.IDLE) {
                        startService(new Intent(this, SallyportVpn.class).setAction(SallyportVpn.ACTION_RESTART));
                    }
                    render();
                })
                .setNegativeButton(android.R.string.cancel, null)
                .show();
    }

    private void importLink() {
        ClipboardManager cm = (ClipboardManager) getSystemService(Context.CLIPBOARD_SERVICE);
        ClipData clip = cm.getPrimaryClip();
        String text = "";
        if (clip != null && clip.getItemCount() > 0) {
            CharSequence t = clip.getItemAt(0).coerceToText(this);
            if (t != null) text = t.toString().trim();
        }
        // The link may come wrapped in other text, as chat apps paste it.
        int at = text.indexOf("sallyport://");
        if (at < 0) {
            Toast.makeText(this, R.string.bad_link, Toast.LENGTH_LONG).show();
            return;
        }
        text = text.substring(at).split("\\s")[0];
        Uri u = Uri.parse(text);
        if (u.getHost() == null || u.getUserInfo() == null) {
            Toast.makeText(this, R.string.bad_link, Toast.LENGTH_LONG).show();
            return;
        }
        prefs.edit().putString(Prefs.KEY_LINK, text).apply();
        Toast.makeText(this, R.string.imported, Toast.LENGTH_SHORT).show();
        if (SallyportVpn.state != SallyportVpn.IDLE) {
            // Reconnect with the new link.
            startService(new Intent(this, SallyportVpn.class).setAction(SallyportVpn.ACTION_RESTART));
        }
        render();
    }

    private void render() {
        String link = Prefs.link(prefs);
        server.setText(link.isEmpty() ? getString(R.string.no_link) : Prefs.linkName(link));
        boolean global = Prefs.mode(prefs).equals(Prefs.MODE_GLOBAL);
        modeHint.setText(global ? R.string.mode_hint_global : R.string.mode_hint_rule);
        brutal.setText(getString(R.string.brutal, brutalName(Prefs.brutal(prefs))));

        int s = SallyportVpn.state;
        String msg = SallyportVpn.message;
        GradientDrawable bg = new GradientDrawable();
        bg.setShape(GradientDrawable.OVAL);
        if (s == SallyportVpn.IDLE) {
            bg.setColor(getColor(R.color.off));
            toggle.setText(R.string.btn_on);
            status.setText(msg == null || msg.isEmpty() ? getString(R.string.state_off) : msg);
        } else {
            bg.setColor(getColor(R.color.accent));
            toggle.setText(R.string.btn_off);
            status.setText(s == SallyportVpn.CONNECTING ? R.string.state_connecting : R.string.state_on);
        }
        toggle.setBackground(bg);
        toggle.setAlpha(s == SallyportVpn.CONNECTING ? 0.7f : 1f);
    }
}
